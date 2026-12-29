package server

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"github.com/bstkhq/go-camcast/internal/jpegrtp"
)

const (
	// payload is the most bytes of a picture in a packet, so that it fits in one of a VPN,
	// of 1280, with room for its headers.
	payload = 1200
	// clockRate is RTP's clock for video, in ticks a second.
	clockRate = 90000
	// linger is how long a channel goes on with nobody watching, in case they come back.
	linger = 3 * time.Second
	// spread is how long a picture takes to leave to a viewer that cannot ask again for
	// what it loses.
	spread = 12 * time.Millisecond
)

// pack turns a picture into packets, or says why it cannot go.
type pack func(f Frame) ([]*rtp.Packet, error)

// stream is what a channel writes to: gortsplib's, which gives the packets to each viewer.
type stream interface {
	WritePacketRTPWithNTP(*description.Media, *rtp.Packet, time.Time) error
}

// channel is one way to watch a camera. It works only while someone does.
type channel struct {
	path   string
	camera *Camera
	log    *slog.Logger
	start  time.Time

	media *description.Media
	// sequence is the next packet's. It goes on after a while with nobody watching, as the
	// server tells whoever comes which one to expect.
	sequence uint16

	mu      sync.Mutex
	viewers map[*gortsplib.ServerSession]viewer
	last    time.Time     // When the last viewer left.
	watched chan struct{} // Holds one when a viewer comes.
}

// viewer is someone who watches.
type viewer struct {
	address, user string
	protocol      gortsplib.Protocol
	since         time.Time
}

func newChannel(path string, camera *Camera, log *slog.Logger) *channel {
	return &channel{
		path: path, camera: camera, start: time.Now(),
		log:     log.With("channel", path),
		media:   &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{&format.MJPEG{}}},
		viewers: map[*gortsplib.ServerSession]viewer{},
		watched: make(chan struct{}, 1),
		// As RTP asks, it does not begin at a number that others can guess.
		sequence: uint16(rand.Uint32()),
	}
}

func (c *channel) join(session *gortsplib.ServerSession, v viewer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.viewers[session]; ok {
		return
	}
	c.viewers[session] = v
	c.log.Info("viewer came", "address", v.address, "user", v.user, "transport", v.protocol, "watching", len(c.viewers))
	select {
	case c.watched <- struct{}{}:
	default:
	}
}

func (c *channel) leave(session *gortsplib.ServerSession, reason error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.viewers[session]
	if !ok {
		return
	}
	delete(c.viewers, session)
	c.last = time.Now()
	c.log.Info("viewer left", "address", v.address, "user", v.user, "after", time.Since(v.since).Round(time.Second), "reason", reason, "watching", len(c.viewers))
}

// watching reports whether anyone watches, and whether the network may lose what they get.
func (c *channel) watching() (any, lossy bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.viewers {
		lossy = lossy || v.protocol != gortsplib.ProtocolTCP
	}
	return len(c.viewers) > 0, lossy
}

// abandoned reports whether nobody has watched for a while.
func (c *channel) abandoned() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.viewers) == 0 && time.Since(c.last) > linger
}

// run sends pictures while someone watches, for as long as the RTSP service lasts.
func (c *channel) run(ctx context.Context, to stream) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.watched:
		}
		for any, _ := c.watching(); any && ctx.Err() == nil; any, _ = c.watching() {
			if err := c.send(ctx, to); err != nil {
				c.log.Error("channel stopped, trying again", "error", err)
				sleep(ctx, retry)
			}
		}
	}
}

// send sends pictures until nobody has watched for a while.
func (c *channel) send(ctx context.Context, to stream) error {
	pack, err := c.packer()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	skip := c.skipper()
	frames := c.camera.Subscribe(ctx, waiting)
	idle := time.NewTicker(linger / 3)
	defer idle.Stop()
	backlog := backlog{every: time.Second / time.Duration(c.camera.source.FPS)}
	for {
		select {
		case <-idle.C:
			if c.abandoned() {
				return nil
			}
		case f, ok := <-frames:
			if !ok {
				return nil
			}
			f = backlog.next(f, frames)
			start := time.Now()
			packets, err := pack(f)
			skip(err)
			c.write(to, packets, f.Captured)
			backlog.sent(time.Since(start))
		}
	}
}

// write gives the packets to whoever watches, spread over a while if any may lose them.
func (c *channel) write(to stream, packets []*rtp.Packet, captured time.Time) {
	_, lossy := c.watching()
	stamp := uint32(int64(captured.Sub(c.start).Seconds() * clockRate))
	start := time.Now()
	for i, packet := range packets {
		if lossy {
			time.Sleep(ahead(i, len(packets), time.Since(start)))
		}
		packet.Timestamp, packet.SequenceNumber = stamp, c.sequence
		c.sequence++
		// It fails only as the service stops. A viewer whose queue is full misses packets,
		// and gortsplib drops one that takes none for ten seconds.
		_ = to.WritePacketRTPWithNTP(c.media, packet, captured)
	}
}

// ahead is how long to wait before a picture's packet i of n. Over UDP a whole picture at
// once is more than a computer's buffer holds. A thread wakes a millisecond late, so it
// sleeps only when a whole one ahead, and sends what it owes when it wakes.
func ahead(i, n int, elapsed time.Duration) time.Duration {
	if early := spread*time.Duration(i)/time.Duration(n) - elapsed; early >= time.Millisecond {
		return early
	}
	return 0
}

// packer returns how the channel's pictures become packets.
func (c *channel) packer() (pack, error) {
	encoder, err := (&format.MJPEG{}).CreateEncoder()
	if err != nil {
		return nil, err
	}
	encoder.PayloadMaxSize = payload
	return func(f Frame) ([]*rtp.Packet, error) {
		stripped, err := jpegrtp.Strip(f.JPEG)
		if err != nil {
			return nil, err
		}
		return encoder.Encode(stripped)
	}, nil
}

// skipper returns what to do with the reason a picture does not go, if there is one. A camera
// may give a broken one now and then, or none that RTP carries, so it is not said each time.
func (c *channel) skipper() func(error) {
	last := ""
	return func(err error) {
		if err != nil && err.Error() != last {
			last = err.Error()
			c.log.Warn("picture skipped", "error", err)
		}
	}
}
