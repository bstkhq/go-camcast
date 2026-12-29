package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bstkhq/go-camcast/client"
	"github.com/bstkhq/go-camcast/internal/video"
	"github.com/bstkhq/go-camcast/server"
)

// share serves a test picture and returns its address.
func share(t *testing.T) string {
	t.Helper()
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
	t.Cleanup(s.Close)
	return "rtsp://" + listen + "/room/original"
}

func TestCamwatchMeasuresAChannel(t *testing.T) {
	t.Parallel()
	if err := video.Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
	address := share(t)
	var out bytes.Buffer
	if err := run(t.Context(), []string{"-for", "3500ms", address}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{" pictures, delay ", "Connections:", "LostPackets:0", "longest gap ", "worst second "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
}

func TestCamwatchRefusesWhatItDoesNotKnow(t *testing.T) {
	for _, args := range [][]string{nil, {"-transport", "pigeon", "rtsp://here/room/live"}, {"-for", "long", "rtsp://here/room/live"}, {"-for", "0s", "rtsp://here/room/live"}, {"-for", "-1s", "rtsp://here/room/live"}, {"http://here"}} {
		if err := run(t.Context(), args, &bytes.Buffer{}); err == nil {
			t.Errorf("camwatch %v was taken", args)
		}
	}
}

// stuck is a reader of the lines that stops for a while at the first one.
type stuck struct {
	bytes.Buffer
	pause time.Duration
}

func (s *stuck) Write(p []byte) (int, error) {
	time.Sleep(s.pause)
	s.pause = 0
	return s.Buffer.Write(p)
}

func TestCamwatchMeasuresTheChannelAndNotWhoReadsIt(t *testing.T) {
	if err := video.Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
	t.Parallel()
	address := share(t)
	out := &stuck{pause: 1500 * time.Millisecond}
	if err := run(t.Context(), []string{"-for", "4500ms", address}, out); err != nil {
		t.Fatal(err)
	}
	var gap time.Duration
	lines := strings.Split(out.String(), "\n")
	for _, line := range lines {
		if text, ok := strings.CutPrefix(line, "longest gap "); ok {
			gap, _ = time.ParseDuration(strings.Split(text, ",")[0])
		}
	}
	if gap == 0 || gap > 500*time.Millisecond {
		t.Errorf("longest gap %v while the reader stopped for 1.5 s:\n%s", gap, out.String())
	}
	if n := strings.Count(out.String(), " pictures, delay "); n != 4 {
		t.Errorf("%d lines of a second, want 4:\n%s", n, out.String())
	}
}

func TestCamwatchCountsUntilItsTimeEnds(t *testing.T) {
	if err := video.Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
	t.Parallel()
	out := &stuck{pause: 3 * time.Second}
	if err := run(t.Context(), []string{"-for", "1500ms", share(t)}, out); err != nil {
		t.Fatal(err)
	}
	var pictures int
	_, counts, _ := strings.Cut(out.String(), " Pictures:")
	if _, err := fmt.Sscan(counts, &pictures); err != nil || pictures == 0 || pictures > 50 {
		t.Errorf("%d pictures in 1.5 s at 30 a second, with %v:\n%s", pictures, err, out.String())
	}
}

// full takes some writes and refuses the next one, as a disk does.
type full struct{ left int }

func (f *full) Write(p []byte) (int, error) {
	if f.left--; f.left == -1 {
		return 0, errors.New("no space left")
	}
	return len(p), nil
}

func TestCamwatchSaysThatItCouldNotWrite(t *testing.T) {
	t.Parallel()
	if err := video.Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
	for writes := range 2 {
		// With nobody at the address there are lines all the same.
		err := run(t.Context(), []string{"-for", "1500ms", "rtsp://127.0.0.1:1/room/original"}, &full{left: writes})
		if err == nil || !strings.Contains(err.Error(), "no space left") {
			t.Errorf("after %d writes it says %v", writes, err)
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
