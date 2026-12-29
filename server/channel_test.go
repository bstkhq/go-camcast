package server

import (
	"log/slog"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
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

func TestAChannelIsAbandonedOnlyAfterAWhile(t *testing.T) {
	session := &gortsplib.ServerSession{}
	c := newChannel("room/original", nil, slog.New(slog.DiscardHandler))
	c.join(session, viewer{address: "here", protocol: gortsplib.ProtocolUDP})
	c.join(session, viewer{address: "here", protocol: gortsplib.ProtocolUDP})
	if any, lossy := c.watching(); !any || !lossy || len(c.viewers) != 1 {
		t.Errorf("watched: %v, lossy: %v, by %d, want one over UDP", any, lossy, len(c.viewers))
	}
	c.last = time.Now().Add(-2 * linger)
	if c.abandoned() {
		t.Error("abandoned with a viewer")
	}
	c.leave(session, nil)
	if c.abandoned() {
		t.Error("abandoned as soon as the last viewer left, who may come back")
	}
	c.last = time.Now().Add(-2 * linger)
	if !c.abandoned() {
		t.Error("not abandoned with nobody for a while")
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
