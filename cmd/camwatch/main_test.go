package main

import (
	"bytes"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bstkhq/go-camcast/client"
	"github.com/bstkhq/go-camcast/server"
)

func TestCamwatchMeasuresAChannel(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := l.Addr().String()
	_ = l.Close()
	s, err := server.Open(server.Config{Listen: listen, Transports: []string{"tcp"}, Cameras: map[string]server.CameraConfig{"room": {
		Capture:  server.Capture{Device: "test:", Size: server.Size{Width: 320, Height: 240}, FPS: 30},
		Channels: map[string]server.Channel{"original": {Format: "jpeg"}},
	}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out bytes.Buffer
	if err := run(t.Context(), []string{"-for", "3500ms", "rtsp://" + listen + "/room/original"}, &out); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
	for _, want := range []string{" pictures, delay ", "Connections:", "LostPackets:0", "longest gap ", "worst second "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
}

func TestCamwatchRefusesWhatItDoesNotKnow(t *testing.T) {
	for _, args := range [][]string{nil, {"-transport", "pigeon", "rtsp://here/room/live"}, {"-for", "long", "rtsp://here/room/live"}, {"http://here"}} {
		if err := run(t.Context(), args, &bytes.Buffer{}); err == nil {
			t.Errorf("camwatch %v was taken", args)
		}
	}
}

func TestSummarySaysWhatWasSeen(t *testing.T) {
	var s summary
	at := time.Now()
	// Ten pictures a second for four seconds, 20 ms late. One of the third second is missing,
	// and another took 50 ms.
	var lines []string
	for i := range 40 {
		ready, delay := at.Add(time.Duration(i)*100*time.Millisecond), 20*time.Millisecond
		if i == 5 {
			delay = 50 * time.Millisecond
		}
		if i != 25 {
			p := client.Picture{Number: uint64(i + 1), Ready: ready, Captured: ready.Add(-delay)}
			s.add(p)
			s.add(p) // Nothing newer came.
		}
		if i%10 == 9 {
			lines = append(lines, s.second())
		}
	}
	if want := "10 pictures, delay 20ms median, 20ms at 95%, 50ms worst"; lines[0] != want {
		t.Errorf("first second %q, want %q", lines[0], want)
	}
	if want := "9 pictures, delay 20ms median, 20ms at 95%, 20ms worst"; lines[2] != want {
		t.Errorf("third second %q, want %q", lines[2], want)
	}
	if got, want := s.total(), "longest gap 200ms, delay 20ms median, 20ms at 95%, 50ms worst\nworst second 9 pictures\n"; got != want {
		t.Errorf("total %q, want %q", got, want)
	}
	if got := new(summary).second(); got != "0 pictures" {
		t.Errorf("a second without any: %q", got)
	}
}
