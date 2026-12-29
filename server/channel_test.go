package server

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/pion/rtp"
)

func TestPicturesLeaveSpreadAndOnTime(t *testing.T) {
	const packets = 185
	// A thread that asks to sleep wakes late, as Linux's do.
	const late = 1200 * time.Microsecond
	var elapsed time.Duration
	together, most := 0, 0
	for i := range packets {
		if wait := ahead(i, packets, elapsed); wait > 0 {
			elapsed += wait + late
			together = 0
		}
		together++
		most = max(most, together)
	}
	if elapsed > spread+2*time.Millisecond {
		t.Errorf("a picture took %v to leave, want about %v", elapsed, spread)
	}
	if most > packets/3 {
		t.Errorf("%d of %d packets left at once", most, packets)
	}
}

// counter is a stream that takes note of its packets.
type counter struct {
	mu      sync.Mutex
	packets []rtp.Packet
	told    bool // Of new parameters.
}

func (c *counter) WritePacketRTPWithNTP(_ *description.Media, packet *rtp.Packet, _ time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.packets = append(c.packets, *packet)
	return nil
}

func (c *counter) ReloadDesc() { c.told = true }

func (c *counter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.packets)
}

// during is how many packets come in a while.
func (c *counter) during(d time.Duration) int {
	before := c.count()
	time.Sleep(d)
	return c.count() - before
}

func TestAChannelStopsWithTheLastViewerAndGoesOnWithTheNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		log := slog.New(slog.DiscardHandler)
		camera := newCamera(ctx, "room", Capture{"test:", Size{64, 48}, 10}, log)
		c := newChannel("room/original", camera, Channel{Format: "jpeg"}, log)
		if err := c.prepare(); err != nil {
			t.Fatal(err)
		}
		out := &counter{}
		var workers sync.WaitGroup
		workers.Go(camera.run)
		workers.Go(func() { c.run(ctx, out) })
		defer workers.Wait()
		defer cancel()

		if n := out.during(10 * time.Second); n > 0 {
			t.Errorf("%d packets with nobody watching", n)
		}
		first, second := &gortsplib.ServerSession{}, &gortsplib.ServerSession{}
		c.join(first, newViewer("", "", gortsplib.ProtocolUDP, nil))
		c.join(first, newViewer("", "", gortsplib.ProtocolUDP, nil)) // It played twice.
		if n := out.during(time.Minute); n < 590 {
			t.Errorf("%d packets in a minute with a viewer, want 600", n)
		}
		c.leave(first, nil)
		if n := out.during(time.Minute); n > 1 {
			t.Errorf("%d packets after the viewer left, want the last picture at most", n)
		}
		c.join(second, newViewer("", "", gortsplib.ProtocolTCP, nil))
		if n := out.during(10 * time.Second); n < 95 {
			t.Errorf("%d packets in 10 s with another viewer, want 100", n)
		}
		out.mu.Lock()
		defer out.mu.Unlock()
		for i := range out.packets[1:] {
			if got, want := out.packets[i+1].SequenceNumber, out.packets[i].SequenceNumber+1; got != want {
				t.Fatalf("packet %d has the number %d, want %d", i+1, got, want)
			}
		}
	})
}

func TestEachChannelHasItsMulticastAddress(t *testing.T) {
	c := Config{Listen: "127.0.0.1:8554", Multicast: "239.1.1.254/30", UDPPort: 9000}
	s := &Server{config: c, channels: map[string]*channel{"room/b": nil, "room/a": nil, "door/c": nil}}
	for range 2 {
		for path, want := range map[string]string{"door/c": "239.1.1.252", "room/a": "239.1.1.253", "room/b": "239.1.1.254"} {
			if got := s.groups()[path]; got.IP.String() != want || got.RTPPort != 9002 || got.RTCPPort != 9003 {
				t.Errorf("%s goes to %+v, want %s", path, got, want)
			}
		}
	}
	h := &handler{streams: map[string]*gortsplib.ServerStream{}, groups: s.groups(), channels: map[string]*channel{"room/a": newChannel("room/a", nil, Channel{Format: "jpeg"}, slog.Default())}}
	service := &gortsplib.Server{Handler: h, RTSPAddress: "127.0.0.1:0"}
	defer service.Close()
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	stream, err := h.open(service, "room/a")
	if err != nil {
		t.Fatal(err)
	}
	for _, to := range stream.MulticastParams {
		if to.IP.String() != "239.1.1.253" {
			t.Errorf("the stream goes to %v", to.IP)
		}
	}
	if n := len(stream.MulticastParams); n != 1 {
		t.Errorf("%d addresses for the only video", n)
	}
}

func TestMulticastIsServedOnlyIfConfigured(t *testing.T) {
	c := Config{Listen: "127.0.0.1:8554", Transports: []string{"multicast"}, UDPPort: 9000, Multicast: "239.1.1.0/24"}
	service := (&Server{config: c}).service(&handler{})
	if service.MulticastIPRange != c.Multicast || service.MulticastRTPPort != 9002 || service.MulticastRTCPPort != 9003 || service.UDPRTPAddress != "" {
		t.Errorf("multicast to %q from %d and %d, and udp from %q", service.MulticastIPRange, service.MulticastRTPPort, service.MulticastRTCPPort, service.UDPRTPAddress)
	}
	c.Transports, c.Multicast = []string{"tcp", "udp"}, ""
	service = (&Server{config: c}).service(&handler{})
	if service.MulticastIPRange != "" || service.UDPRTPAddress != "127.0.0.1:9000" || service.UDPRTCPAddress != "127.0.0.1:9001" {
		t.Errorf("multicast to %q, and udp from %q and %q", service.MulticastIPRange, service.UDPRTPAddress, service.UDPRTCPAddress)
	}
}
