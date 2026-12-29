package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"testing/synctest"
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

// until is where the lines go until some say that pictures came.
type until struct {
	bytes.Buffer
	lines int
	done  func()
}

func (u *until) Write(p []byte) (int, error) {
	if strings.Contains(string(p), " pictures, delay ") {
		if u.lines--; u.lines == 0 {
			u.done()
		}
	}
	return u.Buffer.Write(p)
}

func TestCamwatchMeasuresAChannel(t *testing.T) {
	t.Parallel()
	if err := video.Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
	// It takes what the channel needs to begin, and then three seconds.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	out := &until{lines: 3, done: cancel}
	if err := run(ctx, []string{share(t)}, out); err != nil {
		t.Fatal(err)
	}
	if out.lines > 0 {
		t.Errorf("%d seconds with pictures are missing:\n%s", out.lines, out.String())
	}
	for _, want := range []string{"Connections:", "LostPackets:0", "longest gap ", "worst second "} {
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

// steady is a channel that gives 25 pictures a second from some time on, none of them as a
// second ends.
type steady struct{ begins time.Time }

func begins(after time.Duration) *steady {
	return &steady{time.Now().Add(after + 20*time.Millisecond)}
}

func (s *steady) Stats() client.Stats {
	var pictures uint64
	if since := time.Since(s.begins); since >= 0 {
		pictures = uint64(since/(40*time.Millisecond)) + 1
	}
	return client.Stats{Connections: 1, Pictures: pictures}
}

func (s *steady) Latest() (client.Picture, bool) {
	n := s.Stats().Pictures
	ready := s.begins.Add((time.Duration(n) - 1) * 40 * time.Millisecond)
	return client.Picture{Number: n, Captured: ready, Ready: ready}, n > 0
}

func (s *steady) Close() {}

func TestCamwatchMeasuresTheChannelAndNotHowItBeginsNorWhoReadsIt(t *testing.T) {
	for name, c := range map[string]struct {
		begins, reads time.Duration // When the channel gives pictures, and who reads goes on.
		lines         string
	}{
		"at once":                  {0, 0, "25 25 25 25 25 25"},
		"with a reader that stops": {0, 1500 * time.Millisecond, "25 25 25 25 25 25"},
		"in the second second":     {1400 * time.Millisecond, 0, "0 15 25 25 25 25"},
		"in the fourth":            {3200 * time.Millisecond, 0, "0 0 0 20 25 25"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 6500*time.Millisecond)
				defer cancel()
				out := &stuck{pause: c.reads}
				if err := measure(ctx, begins(c.begins), out); err != nil {
					t.Fatal(err)
				}
				var lines []string
				for line := range strings.Lines(out.String()) {
					if n, _, ok := strings.Cut(line, " pictures"); ok && !strings.HasPrefix(line, "worst") {
						lines = append(lines, strings.TrimSpace(n))
					}
				}
				if got := strings.Join(lines, " "); got != c.lines {
					t.Errorf("%s pictures a second, want %s", got, c.lines)
				}
				if !strings.Contains(out.String(), "longest gap 40ms,") || !strings.Contains(out.String(), "worst second 25 pictures\n") {
					t.Errorf("want 40 ms and 25 pictures at the end:\n%s", out.String())
				}
			})
		})
	}
}

func TestCamwatchCountsUntilItsTimeEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		out := &stuck{pause: 3 * time.Second}
		if err := measure(ctx, begins(0), out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), " Pictures:38 ") {
			t.Errorf("want the 38 pictures of a second and a half:\n%s", out.String())
		}
	})
}

func TestCamwatchSaysNothingOfTheSecondsOfAChannelWithoutPictures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 4500*time.Millisecond)
		defer cancel()
		var out bytes.Buffer
		if err := measure(ctx, begins(time.Hour), &out); err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(out.String(), "0 pictures\n"); n != 4 || strings.Contains(out.String(), "worst") {
			t.Errorf("want four seconds without pictures and no worst one:\n%s", out.String())
		}
	})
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
