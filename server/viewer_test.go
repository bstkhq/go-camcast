package server

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/format"

	"github.com/bstkhq/go-camcast/internal/video"
)

// arrival is a viewer that comes, waits for its turn and takes its seat.
type arrival struct {
	*viewer
	began time.Duration // When its turn came, or 0.
}

func arrive(c *channel) *arrival {
	session := &gortsplib.ServerSession{}
	leave := func() { c.leave(session, nil) }
	a := &arrival{viewer: newViewer("", "", gortsplib.ProtocolTCP, leave)}
	c.join(session, a.viewer)
	go func() {
		if !a.wait(nil) {
			leave()
			return
		}
		a.began = time.Since(a.since)
		a.sit()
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
		"where all are old":    {[]time.Duration{slow, slow}, time.Second},
		"nearly too old":       {[]time.Duration{late - time.Millisecond, fast}, time.Second},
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

// rig is a compressed channel whose camera gives a picture when told to.
type rig struct {
	*channel
	out   *counter
	photo []byte
	log   *bytes.Buffer // To be read once stopped.
	stop  func()
}

func newRig(t *testing.T) *rig {
	t.Helper()
	if err := video.Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
	var photo, lines bytes.Buffer
	if err := jpeg.Encode(&photo, image.NewYCbCr(image.Rect(0, 0, 64, 48), image.YCbCrSubsampleRatio420), nil); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(&lines, nil))
	ctx, cancel := context.WithCancel(t.Context())
	camera := newCamera(ctx, "room", Capture{"test:", Size{64, 48}, 30}, log)
	c := newChannel("room/live", camera, Channel{Format: "h264", Size: Size{64, 48}, FPS: 30, Bitrate: defaultBitrate, Encoder: "cpu"}, log)
	if err := c.prepare(); err != nil {
		t.Fatal(err)
	}
	r := &rig{channel: c, out: &counter{}, photo: photo.Bytes(), log: &lines}
	var workers sync.WaitGroup
	workers.Go(func() { c.run(ctx, r.out) })
	r.stop = func() { cancel(); workers.Wait() }
	t.Cleanup(r.stop)
	return r
}

// shoot gives a picture each 30 ms until there is what is waited for, or n are given.
func (r *rig) shoot(n int, done func() bool) bool {
	for range n {
		if done() {
			return true
		}
		r.camera.deliver(Frame{r.photo, time.Now(), 30})
		time.Sleep(30 * time.Millisecond)
	}
	return done()
}

func (r *rig) sends() bool {
	r.out.mu.Lock()
	defer r.out.mu.Unlock()
	return len(r.out.packets) > 0
}

func TestAnEncoderStartsAgainOnceForAViewerThatWaits(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a := arrive(r.channel)
	// The camera has nothing until long after the encoder starts again.
	time.Sleep(2100 * time.Millisecond)
	if !r.shoot(10, r.sends) {
		t.Error("the viewer gets nothing once there are pictures")
	}
	select {
	case <-a.turn:
	default:
		t.Error("its turn did not come")
	}
	r.stop()
	if starts := strings.Count(r.log.String(), "msg=compressing "); starts != 2 {
		t.Errorf("the encoder started %d times, want 2", starts)
	}
}

func TestAnEncoderIsNotLateForAViewerThatHasBegun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChannel("room/live", nil, Channel{Format: "h264"}, slog.New(slog.DiscardHandler))
		c.opened()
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

func TestNothingIsCompressedOnceTheLastViewerLeaves(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	session := &gortsplib.ServerSession{}
	v := newViewer("", "", gortsplib.ProtocolTCP, nil)
	v.sit()
	r.join(session, v)
	if !r.shoot(100, r.sends) {
		t.Fatal("the viewer gets nothing")
	}
	time.Sleep(100 * time.Millisecond)
	r.leave(session, nil)
	go r.shoot(5, func() bool { return false })
	if n := r.out.during(300 * time.Millisecond); n > 0 {
		t.Errorf("%d packets with nobody watching", n)
	}
}

// slow is a computer that takes a while from a viewer's turn until it is ready.
type slow struct {
	*handler
	delay time.Duration
}

func (s slow) OnPlay(c *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	response, err := s.handler.OnPlay(c)
	time.Sleep(s.delay)
	return response, err
}

func TestAViewerThatTakesTooLongToSitIsToldToComeBack(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		delay time.Duration
		told  string
	}{"in time": {seating / 4, ""}, "too late": {seating * 3 / 2, "503"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			channels := map[string]*channel{r.path: r.channel}
			h := &handler{entering: map[*gortsplib.ServerConn]*viewer{}, channels: channels, streams: map[string]*gortsplib.ServerStream{}}
			service := (&Server{config: Config{Listen: "127.0.0.1:0", Transports: []string{"tcp"}}, channels: channels}).service(h)
			service.Handler = slow{h, c.delay}
			listening := make(chan string, 1)
			service.Listen = func(network, address string) (net.Listener, error) {
				l, err := net.Listen(network, address)
				if err == nil {
					listening <- l.Addr().String()
				}
				return l, err
			}
			if err := service.Start(); err != nil {
				t.Fatal(err)
			}
			defer service.Close()
			if _, err := h.open(service, r.path); err != nil {
				t.Fatal(err)
			}
			url, err := base.ParseURL("rtsp://" + <-listening + "/" + r.path)
			if err != nil {
				t.Fatal(err)
			}
			tcp := gortsplib.ProtocolTCP
			player := &gortsplib.Client{Scheme: url.Scheme, Host: url.Host, Protocol: &tcp}
			if err := player.Start(); err != nil {
				t.Fatal(err)
			}
			defer player.Close()
			session, _, err := player.Describe(url)
			if err != nil {
				t.Fatal(err)
			}
			if err := player.SetupAll(session.BaseURL, session.Medias); err != nil {
				t.Fatal(err)
			}
			told := make(chan error, 1)
			go func() {
				_, err := player.Play(nil)
				told <- err
			}()
			r.shoot(100, func() bool { return len(told) > 0 })
			switch err := <-told; {
			case c.told == "" && err != nil:
				t.Error(err)
			case c.told != "" && (err == nil || !strings.Contains(err.Error(), c.told)):
				t.Errorf("it is told %v, want %s", err, c.told)
			}
		})
	}
}

func TestTheOthersDoNotWaitForAViewerThatIsStuck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChannel("room/live", nil, Channel{Format: "h264"}, slog.New(slog.DiscardHandler))
		expelled := 0
		for range 3 {
			c.join(&gortsplib.ServerSession{}, newViewer("", "", gortsplib.ProtocolTCP, func() { expelled++ }))
		}
		start := time.Now()
		c.admit(0)
		if took := time.Since(start); took > seating {
			t.Errorf("three that never sit hold a picture for %v, want %v at most", took, seating)
		}
		if expelled != 3 {
			t.Errorf("%d are told to come back, want 3", expelled)
		}
	})
}

func TestOneLatePictureIsNotTakenForASlowComputer(t *testing.T) {
	const fast, slow = 30 * time.Millisecond, 400 * time.Millisecond
	for name, c := range map[string]struct {
		before []time.Duration // The ages of the whole pictures before the viewer comes.
		then   []time.Duration // And from then on, the first one after 1.3 s, and each second.
		began  time.Duration
	}{
		"one late":          {[]time.Duration{fast, fast}, []time.Duration{slow, fast}, 2300 * time.Millisecond},
		"one late of three": {[]time.Duration{slow, slow, fast}, []time.Duration{slow, fast}, 2300 * time.Millisecond},
		"always late":       {[]time.Duration{slow, slow}, []time.Duration{slow, slow}, 1300 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				channel := newChannel("room/live", nil, Channel{Format: "h264"}, slog.New(slog.DiscardHandler))
				channel.opened()
				arrive(channel)
				channel.admit(fast)
				for _, age := range c.before {
					channel.admit(age)
				}
				a := arrive(channel)
				time.Sleep(1300 * time.Millisecond)
				for _, age := range c.then {
					channel.admit(age)
					for range 10 {
						if channel.finished() {
							t.Error("the encoder starts again though whole pictures come")
						}
						time.Sleep(100 * time.Millisecond)
					}
				}
				time.Sleep(longest)
				if a.began != c.began {
					t.Errorf("began after %v, want %v", a.began, c.began)
				}
			})
		})
	}
}

func TestAComputerIsAsSlowWithAnotherEncoder(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a := arrive(r.channel)
	// A whole picture each two seconds, more than a viewer waits for before the encoder starts
	// again, and all of them late.
	for range 40 {
		r.camera.deliver(Frame{r.photo, time.Now().Add(-400 * time.Millisecond), 30})
		time.Sleep(66 * time.Millisecond)
	}
	r.stop()
	if a.began == 0 || a.began > 2*time.Second {
		t.Errorf("began after %v, want the first picture of the second encoder", a.began)
	}
	if starts := strings.Count(r.log.String(), "msg=compressing "); starts != 2 {
		t.Errorf("the encoder started %d times, want 2", starts)
	}
}

func TestAComputerIsNotSlowForWhatTheViewersBeforeSaw(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChannel("room/live", nil, Channel{Format: "h264"}, slog.New(slog.DiscardHandler))
		c.opened()
		arrive(c)
		c.admit(400 * time.Millisecond)
		time.Sleep(time.Hour) // It left long ago.
		a := arrive(c)
		c.opened()
		time.Sleep(patience)
		c.admit(400 * time.Millisecond)
		time.Sleep(time.Second)
		c.admit(0)
		synctest.Wait()
		if want := patience + time.Second; a.began != want {
			t.Errorf("began after %v, want %v", a.began, want)
		}
	})
}

func TestAViewerThatSawALatePictureWaitsForTheNext(t *testing.T) {
	const fast, slow = 30 * time.Millisecond, 800 * time.Millisecond
	for name, c := range map[string]struct {
		first time.Duration // When the first whole picture comes. Then there is one each second.
		ages  []time.Duration
		began time.Duration
		gone  time.Duration // When it is told that there is nothing, or 0.
	}{
		"both late":         {1650 * time.Millisecond, []time.Duration{slow, slow}, 2650 * time.Millisecond, 0},
		"both late, sooner": {1450 * time.Millisecond, []time.Duration{slow, slow}, 2450 * time.Millisecond, 0},
		"only the first":    {1650 * time.Millisecond, []time.Duration{slow, fast}, 2650 * time.Millisecond, 0},
		"and no more":       {1650 * time.Millisecond, []time.Duration{slow}, 0, 1650*time.Millisecond + longest},
		"none":              {time.Minute, nil, 0, longest},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				channel := newChannel("room/live", nil, Channel{Format: "h264"}, slog.New(slog.DiscardHandler))
				channel.opened()
				a := arrive(channel)
				start := time.Now()
				go func() {
					time.Sleep(c.first)
					for _, age := range c.ages {
						channel.admit(age)
						time.Sleep(time.Second)
					}
				}()
				var gone time.Duration
				for range 100 {
					time.Sleep(50 * time.Millisecond)
					synctest.Wait()
					if any, _ := channel.watching(); !any && gone == 0 {
						gone = time.Since(start)
					}
				}
				time.Sleep(time.Minute)
				if a.began != c.began || gone != c.gone {
					t.Errorf("began after %v and gone after %v, want %v and %v", a.began, gone, c.began, c.gone)
				}
			})
		})
	}
}

func TestAPictureIsNotOldWhenOneOfTwoViewersIsStuck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, age := range []time.Duration{0, 60 * time.Millisecond, late - settling} {
			c := newChannel("room/live", nil, Channel{Format: "h264"}, slog.New(slog.DiscardHandler))
			ready := arrive(c)
			c.join(&gortsplib.ServerSession{}, newViewer("", "", gortsplib.ProtocolTCP, func() {}))
			start := time.Now()
			c.admit(age)
			select {
			case <-ready.seated:
			default:
				t.Error("the one that is ready does not begin")
			}
			if old := age + time.Since(start); old > late {
				t.Errorf("a picture %v old is sent when it is %v old, want %v at most", age, old, late)
			}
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
