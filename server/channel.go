package server

import (
	"cmp"
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"github.com/bstkhq/go-camcast/internal/jpegrtp"
)

const (
	// payload is the most bytes of a picture in a packet, so that it fits in one of a VPN,
	// of 1280, with room for its headers.
	payload = 1200
	// clockRate is RTP's clock for video, in ticks a second.
	clockRate = 90000
	// spread is how long a picture takes to leave to a viewer that cannot ask again for
	// what it loses.
	spread = 12 * time.Millisecond
)

// parcel is a picture in packets.
type parcel struct {
	packets  []*rtp.Packet
	captured time.Time
	whole    bool // It needs no other picture.
}

// packer turns a channel's pictures into packets. It gives none for a picture that cannot go,
// and fails when no other one can either.
type packer interface {
	pack(f Frame) ([]parcel, error)
	close()
}

// stream is what a channel writes to: gortsplib's, which gives the packets to each viewer.
type stream interface {
	WritePacketRTPWithNTP(*description.Media, *rtp.Packet, time.Time) error
	// ReloadDesc tells who comes from then on of a change of the channel's parameters.
	ReloadDesc()
}

// channel is one way to watch a camera. It works only while someone does.
type channel struct {
	path   string
	camera *Camera
	config Channel
	log    *slog.Logger
	start  time.Time

	media   *description.Media // How viewers are told of it, once prepared.
	encoder string             // The one that works, or none if it has to be found.
	// sequence is the next packet's. It goes on after a while with nobody watching, as the
	// server tells whoever comes which one to expect.
	sequence uint16

	mu      sync.Mutex
	viewers map[*gortsplib.ServerSession]*viewer
	watched chan struct{} // Holds one when a viewer comes.
	whole   time.Time     // When the encoder began, or gave its last whole picture.
	// slow is how many of these came late one after another, of one encoder or several, since
	// there is somebody to watch.
	slow int
}

func newChannel(path string, camera *Camera, config Channel, log *slog.Logger) *channel {
	return &channel{
		path: path, camera: camera, config: config, start: time.Now(),
		log:     log.With("channel", path),
		viewers: map[*gortsplib.ServerSession]*viewer{},
		watched: make(chan struct{}, 1),
		// As RTP asks, it does not begin at a number that others can guess.
		sequence: uint16(rand.Uint32()),
	}
}

// join adds a viewer, whose turn may come later. One that joined already has had its turn.
func (c *channel) join(session *gortsplib.ServerSession, v *viewer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, again := c.viewers[session]
	if again || !c.compressed() {
		v.begun = true
		close(v.turn)
	}
	if again {
		return
	}
	if len(c.viewers) == 0 {
		c.slow = 0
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
				c.encoder = "" // Another one may work.
				sleep(ctx, retry)
			}
		}
	}
}

// send sends pictures until nobody watches, or it is better to start again.
func (c *channel) send(ctx context.Context, to stream) error {
	packer, err := c.packer(to)
	if err != nil {
		return err
	}
	defer packer.close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	frames := c.camera.Subscribe(ctx, waiting)
	// With no pictures it has to look too.
	look := time.NewTicker(time.Second)
	defer look.Stop()
	pace := newPace(c.config.FPS, c.camera.source.FPS)
	backlog := backlog{every: c.interval()}
	for c.opened(); !c.finished(); {
		select {
		case <-look.C:
		case f, ok := <-frames:
			if !ok {
				return nil
			}
			if f = backlog.next(f, frames); !pace.due(f.Captured) {
				continue
			}
			start := time.Now()
			if err := c.relay(to, packer, f); err != nil {
				return err
			}
			backlog.sent(time.Since(start))
		}
	}
	return nil
}

// relay gives viewers what a camera's picture turns into, if there is still any.
func (c *channel) relay(to stream, packer packer, f Frame) error {
	if any, _ := c.watching(); !any {
		return nil
	}
	parcels, err := packer.pack(f)
	for _, p := range parcels {
		if p.whole {
			c.admit(time.Since(p.captured))
		}
		c.write(to, p.packets, p.captured)
	}
	return err
}

// interval is the time between two pictures of the channel.
func (c *channel) interval() time.Duration {
	return time.Second / time.Duration(cmp.Or(c.config.FPS, c.camera.source.FPS))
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

// prepare finds how the channel is described to viewers. A compressed one tries its encoder,
// so that one that cannot work says so before anyone watches.
func (c *channel) prepare() error {
	if c.media == nil {
		c.media = &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{c.format()}}
	}
	if c.compressed() && c.encoder == "" {
		return c.choose()
	}
	return nil
}

func (c *channel) packer(to stream) (packer, error) {
	switch f := c.media.Formats[0].(type) {
	case *format.H264:
		encoder, err := f.CreateEncoder()
		if err != nil {
			return nil, err
		}
		encoder.PayloadMaxSize = payload
		return c.compressor(to, encoder.Encode, h264.IsRandomAccess)
	case *format.H265:
		encoder, err := f.CreateEncoder()
		if err != nil {
			return nil, err
		}
		encoder.PayloadMaxSize = payload
		return c.compressor(to, encoder.Encode, h265.IsRandomAccess)
	}
	encoder, err := (&format.MJPEG{}).CreateEncoder()
	if err != nil {
		return nil, err
	}
	encoder.PayloadMaxSize = payload
	return &stripper{encoder.Encode, c.skipper()}, nil
}

// stripper sends the camera's own JPEGs.
type stripper struct {
	packetise func(jpeg []byte) ([]*rtp.Packet, error)
	skip      func(error)
}

func (s *stripper) pack(f Frame) ([]parcel, error) {
	stripped, err := jpegrtp.Strip(f.JPEG)
	if err != nil {
		s.skip(err)
		return nil, nil
	}
	packets, err := s.packetise(stripped)
	if err != nil {
		s.skip(err)
		return nil, nil
	}
	return []parcel{{packets, f.Captured, true}}, nil
}

func (s *stripper) close() {}

// skipper returns what to do with the reason a picture does not go. A camera may give a broken
// one now and then, or none that RTP carries, so it is not said each time.
func (c *channel) skipper() func(error) {
	last := ""
	return func(err error) {
		if err.Error() != last {
			last = err.Error()
			c.log.Warn("picture skipped", "error", err)
		}
	}
}
