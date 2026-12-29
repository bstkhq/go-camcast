// Package client watches a channel of package server, or of any RTSP camera, and gives its
// newest picture. It connects again on its own.
package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"net"
	"net/netip"
	neturl "net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/pion/rtp"

	"github.com/bstkhq/go-camcast/internal/video"
)

const (
	// silence is how long a channel may give nothing before the client connects again. One
	// that gives pictures that need a lost one is not silent: a whole one is on its way.
	silence = 3 * time.Second
	// answer is how long a server has to answer, more than this library's waits for a picture
	// that a viewer can begin with.
	answer = 6 * time.Second
	retry  = 500 * time.Millisecond
	// fresh is how long a picture counts as what the camera sees now.
	fresh = time.Second
)

// Transport is how pictures travel.
type Transport int

const (
	// TCP sends lost packets again. It is the one to use unless measured otherwise.
	TCP Transport = iota
	// UDP loses a picture with each packet lost, and never waits for one.
	UDP
	// Multicast is UDP to a whole network at once. The server must offer it.
	Multicast
)

var protocols = map[Transport]gortsplib.Protocol{
	TCP: gortsplib.ProtocolTCP, UDP: gortsplib.ProtocolUDP, Multicast: gortsplib.ProtocolUDPMulticast,
}

// Options are how to watch. The zero value is the usual way.
type Options struct {
	Transport Transport
	// Log gets each connection and what ends it. Nil means slog's default.
	Log *slog.Logger
}

// Picture is one picture, for reading only. It stays valid for as long as it is held.
type Picture struct {
	Image *image.RGBA
	// Number counts the pictures of this client from 1, so a new one is told from the last.
	Number uint64
	// Captured is when the server's computer had it from the camera, by that computer's
	// clock. It is zero until the server says what time that clock has. This library's
	// server says it as a connection begins; others may take some seconds, or never do.
	Captured time.Time
	// Ready is when it was ready to paint, by this computer's clock.
	Ready time.Time
}

// Stats counts since the client opened.
type Stats struct {
	Connections uint64
	Pictures    uint64 // Ready to paint.
	LostPackets uint64
	Skipped     uint64 // Came and were not painted: broken, late or in need of a lost one.
	Rested      uint64 // Came and were not given because of a rest.
}

// Client watches a channel.
type Client struct {
	url     *base.URL
	options Options
	cancel  context.CancelFunc
	done    chan struct{}

	mu     sync.Mutex
	latest Picture
	stats  Stats
	turns  atomic.Uint64 // The turn of now. It changes along with latest.
}

// turn counts the times that a client began to rest or went on, so it rests in the odd ones.
type turn uint64

func (t turn) rests() bool { return t%2 == 1 }

// Open starts to watch an address as rtsp://host:8554/room/live and returns at once. It
// fails only for an address that is not one, or where FFmpeg's libraries are missing.
func Open(address string, options Options) (*Client, error) {
	url, err := parse(address)
	if err != nil {
		return nil, err
	}
	if _, ok := protocols[options.Transport]; !ok {
		return nil, fmt.Errorf("unknown transport %d", options.Transport)
	}
	if err := video.Load(); err != nil {
		return nil, err
	}
	if options.Log == nil {
		options.Log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{url: url, options: options, cancel: cancel, done: make(chan struct{})}
	go c.run(ctx)
	return c, nil
}

func parse(address string) (*base.URL, error) {
	url, err := base.ParseURL(address)
	if err != nil {
		return nil, err
	}
	host, port := (*neturl.URL)(url).Hostname(), (*neturl.URL)(url).Port()
	at := host
	if ip, err := netip.ParseAddr(host); err == nil && ip.Is6() {
		at = "[" + host + "]"
	} else if strings.ContainsAny(host, ":[]") {
		return nil, fmt.Errorf("host %q, want a name or an IP address", host)
	}
	if url.Host != at && url.Host != at+":"+port {
		return nil, fmt.Errorf("host %q, want a name or an IP address, and a port", url.Host)
	}
	return url, checkPort(port)
}

func checkPort(port string) error {
	if n, err := strconv.ParseUint(port, 10, 16); port != "" && (err != nil || n == 0) {
		return fmt.Errorf("port %q, want one from 1 to 65535", port)
	}
	return nil
}

// Close stops watching and waits until it has.
func (c *Client) Close() {
	c.cancel()
	<-c.done
}

// Latest returns the newest picture without waiting, if it came within the last second.
func (c *Client) Latest() (Picture, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest, time.Since(c.latest.Ready) < fresh
}

// Rest has the client give no picture until it is told to go on, and spares the work of
// decoding those of a JPEG channel. In H.264 and H.265 each picture needs others, so they are
// still decoded. The client stays connected, and connects again if it has to. After a rest
// Latest has nothing until the next picture comes. It may be called at any time, from any
// goroutine, and saying the same again changes nothing.
func (c *Client) Rest(rest bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if rest == c.turn().rests() {
		return
	}
	c.turns.Add(1)
	c.latest = Picture{}
}

// turn is the one of now.
func (c *Client) turn() turn { return turn(c.turns.Load()) }

// hides reports whether a picture that came in a turn is not to be given: the client rests, or
// has done so since. It takes the lock as held.
func (c *Client) hides(came turn) bool { return came.rests() || came != c.turn() }

// spares counts a picture that is not decoded because of a rest, and is false for one to decode.
func (c *Client) spares(p compressed) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hides(p.turn) {
		return false
	}
	c.stats.Rested++
	return true
}

// Stats returns the counts so far.
func (c *Client) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

func (c *Client) count(add func(*Stats)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	add(&c.stats)
}

func (c *Client) skip(pictures int) {
	c.count(func(s *Stats) { s.Skipped += uint64(pictures) })
}

func (c *Client) run(ctx context.Context) {
	defer close(c.done)
	log := c.options.Log.With("channel", c.url.Path)
	came := func() uint64 { s := c.Stats(); return s.Pictures + s.Rested }
	for last := ""; ctx.Err() == nil; {
		before := came()
		err := c.watch(ctx, log)
		if ctx.Err() != nil {
			return
		}
		if came() > before {
			last = ""
		}
		if fmt.Sprint(err) != last {
			log.Warn("camera lost, trying again", "error", err)
		}
		last = fmt.Sprint(err)
		select {
		case <-ctx.Done():
		case <-time.After(retry):
		}
	}
}

// watch watches until something fails.
func (c *Client) watch(ctx context.Context, log *slog.Logger) error {
	protocol := protocols[c.options.Transport]
	conn := &gortsplib.Client{
		Scheme: c.url.Scheme, Host: c.url.Host, Protocol: &protocol,
		ReadTimeout: answer, WriteTimeout: silence,
		DialContext:   (&net.Dialer{Timeout: silence}).DialContext,
		OnDecodeError: func(error) {}, // Counted as lost packets or skipped pictures.
	}
	if err := conn.Start(); err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, conn.Close)()
	session, _, err := conn.Describe(c.url)
	if err != nil {
		return err
	}
	media, t, err := findTrack(session)
	if err != nil {
		return err
	}
	if _, err := conn.Setup(session.BaseURL, media, 0, 0); err != nil {
		return err
	}
	return c.play(ctx, log, conn, media, t)
}

func (c *Client) play(ctx context.Context, log *slog.Logger, conn *gortsplib.Client, media *description.Media, t *track) error {
	decoder, err := video.NewDecoder(t.codec)
	if err != nil {
		return err
	}
	defer decoder.Close()
	pictures := newQueue(t.codec)
	described := t.parameters
	conn.OnPacketsLost = func(lost uint64) {
		c.count(func(s *Stats) { s.LostPackets += lost })
		t.lost()
	}
	conn.OnPacketRTP(media, t.format, func(packet *rtp.Packet) {
		for _, picture := range t.add(packet, c.turn()) {
			// It may be the picture before this packet's.
			captured, _ := conn.PacketNTP(media, &rtp.Packet{Header: rtp.Header{PayloadType: packet.PayloadType, Timestamp: picture.at}})
			c.skip(pictures.add(picture, captured))
		}
	})
	if _, err := conn.Play(nil); err != nil {
		return err
	}
	c.count(func(s *Stats) { s.Connections++ })
	log.Info("watching", "format", t.codec)
	ended := make(chan error, 1)
	go func() { ended <- conn.Wait() }()
	err = c.decode(ctx, &reader{Decoder: decoder, alone: t.codec == video.JPEG, good: described, proven: &t.proven, skip: c.skip}, pictures, ended)
	conn.Close() // Nothing more comes after it.
	decoder.Flush()
	c.skip(t.left() + pictures.left() + decoder.Dropped())
	return err
}

// decode makes pictures ready until the connection ends or nothing comes.
func (c *Client) decode(ctx context.Context, decoder *reader, pictures *queue, ended <-chan error) error {
	quiet := time.NewTimer(silence)
	defer quiet.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-ended:
			return err
		case <-quiet.C:
			return errors.New("the channel gives no pictures")
		case <-pictures.came:
			quiet.Reset(silence)
		case <-pictures.ready:
			c.paint(decoder, pictures)
		}
	}
}

// paint makes ready what waits.
func (c *Client) paint(decoder *reader, pictures *queue) {
	for next, ok := pictures.pop(); ok; next, ok = pictures.pop() {
		if decoder.alone && c.spares(next) {
			continue
		}
		if next.turn != decoder.turn {
			decoder.turn = next.turn
			c.count(func(s *Stats) { s.Rested += uint64(decoder.Forget()) })
		}
		picture, captured, err := decoder.read(next)
		if err != nil {
			c.skip(1 + pictures.spoiled())
		}
		if picture != nil {
			c.show(picture, captured, next.turn)
		}
	}
}

// reader decodes a channel's pictures, and remembers the last parameters that worked, or those
// of the description until some have.
type reader struct {
	*video.Decoder
	alone  bool // No picture needs another.
	turn   turn // The last picture's.
	good   known
	proven *proven
	skip   func(pictures int)
	doubts doubts // Those of the whole pictures since the last one that could be read.
}

// read decodes a picture. A whole one that cannot be read with the newest parameters is read
// with the last ones that could, as those may have come damaged.
func (r *reader) read(p compressed) (*image.RGBA, time.Time, error) {
	picture, captured, err := r.with(p.parameters, p)
	if !p.whole {
		return picture, captured, err
	}
	r.skip(r.doubts.add(p.doubts...) + r.doubts.replace(p.parameters))
	if err == nil {
		r.good, r.doubts = p.parameters, nil
		r.proven.add(p.names)
		return picture, captured, nil
	}
	if slices.EqualFunc(p.parameters, r.good, func(a, b parameters) bool { return bytes.Equal(a.unit, b.unit) }) {
		return picture, captured, err
	}
	if picture, captured, err = r.with(r.good, p); err == nil {
		r.skip(r.doubts.total())
		r.doubts = nil
	}
	return picture, captured, err
}

func (r *reader) with(parameters known, p compressed) (*image.RGBA, time.Time, error) {
	picture, captured, err := r.Decode(slices.Concat(join(parameters.units()), p.data), p.captured)
	r.skip(r.Dropped())
	return picture, captured, err
}

// show gives a picture that came in a turn.
func (c *Client) show(painted *image.RGBA, captured time.Time, came turn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hides(came) {
		c.stats.Rested++
		return
	}
	c.stats.Pictures++
	c.latest = Picture{Image: painted, Number: c.stats.Pictures, Captured: captured, Ready: time.Now()}
}
