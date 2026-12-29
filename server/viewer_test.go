package server

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/format"

	"github.com/bstkhq/go-camcast/internal/video"
)

// arrival is a viewer that comes, waits for its turn and takes its seat.
type arrival struct {
	*viewer
	began time.Duration // When its turn came, or 0.
}

func arrive(c *channel) *arrival {
	a := &arrival{viewer: newViewer("", "", gortsplib.ProtocolTCP)}
	c.join(&gortsplib.ServerSession{}, a.viewer)
	go func() {
		if a.wait(nil) {
			a.began = time.Since(a.since)
			close(a.seated)
		}
	}()
	return a
}

func TestAViewerBeginsWithAWholePictureThatIsNotOld(t *testing.T) {
	const fast, slow = 30 * time.Millisecond, 400 * time.Millisecond
	for name, c := range map[string]struct {
		ages  []time.Duration // Of a whole picture each second, from the start.
		began time.Duration
	}{
		"at once":              {[]time.Duration{fast}, 0},
		"after an old one":     {[]time.Duration{slow, fast}, time.Second},
		"where all are old":    {[]time.Duration{slow, slow, slow}, 2 * time.Second},
		"where there are none": {nil, 0},
		"with a turn too late": {[]time.Duration{slow}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				channel := newChannel("room/live", nil, Channel{Format: "h264"}, slog.New(slog.DiscardHandler))
				a := arrive(channel)
				synctest.Wait()
				turn := func() bool {
					select {
					case <-a.turn:
						return true
					default:
						return false
					}
				}
				for i, age := range c.ages {
					channel.admit(age)
					synctest.Wait()
					last := i == len(c.ages)-1 && name != "with a turn too late"
					if turn() != last {
						t.Errorf("after picture %d, %v old, its turn came: %v", i, age, turn())
					}
					time.Sleep(time.Second)
				}
				time.Sleep(longest)
				if a.began != c.began {
					t.Errorf("began after %v, want %v", a.began, c.began)
				}
			})
		})
	}
}

func TestAnEncoderStartsAgainForAViewerThatWaitsTooLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChannel("room/live", nil, Channel{Format: "h264"}, slog.New(slog.DiscardHandler))
		if !c.finished() {
			t.Error("it goes on with nobody")
		}
		arrive(c)
		c.admit(0)
		time.Sleep(time.Minute)
		if c.finished() {
			t.Error("it stops for a viewer that has begun")
		}
		arrive(c)
		time.Sleep(overdue)
		if c.finished() {
			t.Error("it does not wait for the next whole picture")
		}
		time.Sleep(time.Millisecond)
		if !c.finished() {
			t.Error("it lets a viewer wait more than there is between two whole pictures")
		}
		time.Sleep(longest)
	})
}

func TestTheOthersDoNotWaitForAViewerThatIsStuck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChannel("room/live", nil, Channel{Format: "h264"}, slog.New(slog.DiscardHandler))
		for range 3 {
			c.join(&gortsplib.ServerSession{}, newViewer("", "", gortsplib.ProtocolTCP))
		}
		start := time.Now()
		c.admit(0)
		if took := time.Since(start); took > seating {
			t.Errorf("three that never sit hold a picture for %v, want %v at most", took, seating)
		}
	})
}

func TestAnotherEncoderIsFoundWhenTheOneThatWorkedDoesNot(t *testing.T) {
	if err := video.Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	log := slog.New(slog.DiscardHandler)
	camera := newCamera(ctx, "room", Capture{"test:", Size{64, 48}, 30}, log)
	c := newChannel("room/live", camera, Channel{Format: "h264", Size: Size{64, 48}, FPS: 30, Bitrate: defaultBitrate, Encoder: "cpu"}, log)
	if err := c.prepare(); err != nil {
		t.Fatal(err)
	}
	found := c.encoder
	// As a graphics card that is busy when somebody comes.
	c.encoder = "h264_gone"
	told := c.media.Formats[0].(*format.H264)
	told.SPS, told.PPS = []byte{0x67, 1}, []byte{0x68, 1}
	out := &counter{}
	var workers sync.WaitGroup
	workers.Go(camera.run)
	workers.Go(func() { c.run(ctx, out) })
	arrive(c)
	if n := out.during(2 * time.Second); n < 30 {
		t.Errorf("%d packets in two seconds", n)
	}
	cancel()
	workers.Wait()
	if c.encoder != found || len(told.SPS) < 5 || len(told.PPS) < 3 || !out.told {
		t.Errorf("encoder %q with the parameters %x and %x, and viewers told: %v", c.encoder, told.SPS, told.PPS, out.told)
	}
}
