package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bstkhq/go-camcast/client"
	"github.com/bstkhq/go-camcast/internal/video"
)

func TestTheExampleFileIsSeenOnEachChannel(t *testing.T) {
	if err := video.Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := l.Addr().String()
	_ = l.Close()
	example, err := os.ReadFile("camcast.yml")
	if err != nil {
		t.Fatal(err)
	}
	// As it is, but for a port that others may use and the graphics card.
	text := strings.NewReplacer("127.0.0.1:8554", listen, "format: h264", "format: h264, encoder: cpu").Replace(string(example))
	path := filepath.Join(t.TempDir(), "camcast.yml")
	if err := os.WriteFile(path, []byte(text+"\ntransports: [tcp]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- run(ctx, []string{path}) }()
	for channel, width := range map[string]int{"original": 1280, "live": 1280, "small": 640} {
		c, err := client.Open("rtsp://"+listen+"/room/"+channel, client.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
			if p, ok := c.Latest(); ok {
				if got := p.Image.Rect.Dx(); got != width {
					t.Errorf("%s is %d pixels wide, want %d", channel, got, width)
				}
				break
			}
			if time.Since(start) > 15*time.Second {
				t.Fatalf("no picture of %s in 15 s: %+v", channel, c.Stats())
			}
		}
	}
	cancel()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}

func TestWhatCannotBeServedIsSaid(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.yml")
	if err := os.WriteFile(bad, []byte("listen: 0.0.0.0:8554\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{bad + "x"}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("without its file it says %v", err)
	}
	for want, args := range map[string][]string{"usage": nil, "every address": {bad}} {
		if err := run(t.Context(), args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("camcast %v says %v, want something about %q", args, err, want)
		}
	}
}
