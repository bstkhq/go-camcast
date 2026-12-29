package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/bstkhq/go-camcast/client"
	"github.com/bstkhq/go-camcast/internal/video"
)

func TestTheExampleIsSeenOnItsTwoChannels(t *testing.T) {
	if err := video.Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
	// An address of this computer that is only this process's, as others may use the ports.
	id := os.Getpid()
	listen := fmt.Sprintf("127.%d.%d.%d:8554", 1+id>>16&0x7f, id>>8&0xff, id&0xff)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- run(ctx, "test:", listen, "cpu") }()
	for _, channel := range []string{"original", "live"} {
		c, err := client.Open("rtsp://"+listen+"/room/"+channel, client.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		for start := time.Now(); c.Stats().Pictures < 30; time.Sleep(10 * time.Millisecond) {
			if time.Since(start) > 15*time.Second {
				t.Fatalf("%s: %+v in 15 s, want 30 pictures", channel, c.Stats())
			}
		}
	}
	cancel()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}
