package server_test

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"github.com/bstkhq/go-camcast/internal/video"
	"github.com/bstkhq/go-camcast/server"
)

func needFFmpeg(t *testing.T) {
	t.Helper()
	if err := video.Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
}

// unpacker returns what makes pictures of a compressed video's packets, and tells whether one
// is whole. It fails if viewers were not told the video's parameters.
func unpacker(session *description.Session) (*description.Media, format.Format, func(*rtp.Packet) ([][]byte, uint32, error), func([][]byte) bool, error) {
	var video4 *format.H264
	if media := session.FindFormat(&video4); media != nil && len(video4.SPS) > 0 && len(video4.PPS) > 0 {
		d, err := video4.CreateDecoder()
		return media, video4, d.Decode2, h264.IsRandomAccess, err
	}
	var video5 *format.H265
	if media := session.FindFormat(&video5); media != nil && len(video5.VPS) > 0 && len(video5.SPS) > 0 && len(video5.PPS) > 0 {
		d, err := video5.CreateDecoder()
		return media, video5, d.Decode2, h265.IsRandomAccess, err
	}
	return nil, nil, nil, nil, errors.New("no compressed video that says its parameters")
}

// visit watches a compressed channel until it has n pictures, and returns whether the first
// one was whole and how long the rest took.
func visit(t *testing.T, address string, n int) (whole bool, took time.Duration) {
	t.Helper()
	whole, took, err := see(address, n)
	if err != nil {
		t.Fatal(err)
	}
	return whole, took
}

// describe asks for a channel until it is there.
func describe(url *base.URL) (*gortsplib.Client, *description.Session, error) {
	tcp := gortsplib.ProtocolTCP
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		c := &gortsplib.Client{Scheme: url.Scheme, Host: url.Host, Protocol: &tcp}
		if err := c.Start(); err != nil {
			return nil, nil, err
		}
		session, _, err := c.Describe(url)
		if err == nil {
			return c, session, nil
		}
		c.Close()
		if time.Since(start) > 10*time.Second {
			return nil, nil, err
		}
	}
}

// see is visit for any goroutine.
func see(address string, n int) (whole bool, took time.Duration, err error) {
	url, err := base.ParseURL(address)
	if err != nil {
		return false, 0, err
	}
	c, session, err := describe(url)
	if err != nil {
		return false, 0, err
	}
	defer c.Close()
	media, video, unpack, isWhole, err := unpacker(session)
	if err != nil {
		return false, 0, err
	}
	if _, err := c.Setup(session.BaseURL, media, 0, 0); err != nil {
		return false, 0, err
	}
	pictures := make(chan [][]byte, 1000)
	c.OnPacketRTP(media, video, func(p *rtp.Packet) {
		if units, _, err := unpack(p); err == nil {
			pictures <- units
		}
	})
	if _, err := c.Play(nil); err != nil {
		return false, 0, err
	}
	var start time.Time
	for i := range n {
		select {
		case units := <-pictures:
			if i == 0 {
				whole, start = isWhole(units), time.Now()
			}
		case <-time.After(15 * time.Second):
			return false, 0, fmt.Errorf("%d pictures of %s, want %d", i, address, n)
		}
	}
	return whole, time.Since(start), nil
}

func TestACompressedChannelWorksOnlyWhileWatched(t *testing.T) {
	t.Parallel()
	needFFmpeg(t)
	c := config(t, picture(t, 320, 240))
	c.Cameras["room"].Channels["live"] = server.Channel{Format: "h264", Encoder: "cpu"}
	c.Cameras["room"].Channels["slow"] = server.Channel{Format: "h265", Encoder: "cpu", FPS: 10, Size: server.Size{Width: 160, Height: 120}}
	_, log := serve(t, c)
	wait(t, "encoder for each channel", func() bool { return log.count("encoder found") == 2 })
	if log.count("compressing") > 0 {
		t.Error("it compresses with nobody watching")
	}
	for channel, every := range map[string]time.Duration{"live": time.Second / 30, "slow": time.Second / 10} {
		whole, took := visit(t, "rtsp://"+c.Listen+"/room/"+channel, 21)
		if !whole {
			t.Errorf("%s does not begin with a whole picture", channel)
		}
		if want := 20 * every; took < want*8/10 || took > want*13/10 {
			t.Errorf("%s: 20 pictures in %v, want %v", channel, took, want)
		}
	}
	wait(t, "end of both", func() bool { return log.count("compressing no more") == 2 })
}

func TestEachViewerBeginsWithAWholePicture(t *testing.T) {
	t.Parallel()
	needFFmpeg(t)
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			t.Parallel()
			c := config(t, picture(t, 320, 240))
			c.Cameras["room"].Channels["live"] = server.Channel{Format: codec, Encoder: "cpu"}
			_, log := serve(t, c)
			address := "rtsp://" + c.Listen + "/room/live"
			// One after another, and then while someone watches.
			for range 3 {
				if whole, _ := visit(t, address, 3); !whole {
					t.Error("one that comes back begins in the middle")
				}
			}
			var others sync.WaitGroup
			defer others.Wait()
			others.Go(func() {
				if _, _, err := see(address, 100); err != nil {
					t.Error(err)
				}
			})
			for range 3 {
				time.Sleep(130 * time.Millisecond)
				if whole, _ := visit(t, address, 3); !whole {
					t.Error("one more begins in the middle")
				}
			}
			others.Wait()
			if stops := log.count("channel stopped"); stops > 0 {
				t.Errorf("the encoder failed %d times", stops)
			}
		})
	}
}

func TestACompressedChannelWithNoPicturesSaysSo(t *testing.T) {
	t.Parallel()
	needFFmpeg(t)
	c := config(t, picture(t, 320, 240))
	room := c.Cameras["room"]
	room.Capture.Device = "file:" + t.TempDir() + "/none"
	room.Channels["live"] = server.Channel{Format: "h264", Encoder: "cpu"}
	c.Cameras["room"] = room
	_, log := serve(t, c)
	wait(t, "encoder", func() bool { return log.count("encoder found") == 1 })
	url, err := base.ParseURL("rtsp://" + c.Listen + "/room/live")
	if err != nil {
		t.Fatal(err)
	}
	viewer := &gortsplib.Client{Scheme: url.Scheme, Host: url.Host}
	if err := viewer.Start(); err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	session, _, err := viewer.Describe(url)
	if err != nil {
		t.Fatal(err)
	}
	if err := viewer.SetupAll(session.BaseURL, session.Medias); err != nil {
		t.Fatal(err)
	}
	if _, err := viewer.Play(nil); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("a viewer is told %v, want 503", err)
	}
}

func TestAnEncoderThatIsNotHereHoldsNoOtherChannelBack(t *testing.T) {
	t.Parallel()
	needFFmpeg(t)
	c := config(t, picture(t, 320, 240))
	c.Cameras["room"].Channels["live"] = server.Channel{Format: "h264", Encoder: "nothing"}
	_, log := serve(t, c)
	address := "rtsp://" + c.Listen + "/room/"
	watch(t, address+"original", gortsplib.ProtocolTCP).next(t)
	wait(t, "reason in the log", func() bool { return log.count("not in this FFmpeg") == 1 })
	if p, err := play(address+"live", gortsplib.ProtocolTCP); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a channel without an encoder answers %v and %v", p, err)
	}
}

func TestACompressedChannelSkipsBrokenPictures(t *testing.T) {
	t.Parallel()
	needFFmpeg(t)
	// Its last bytes say it ends, and most of its middle is missing.
	good := picture(t, 320, 240)
	broken := append(append([]byte{}, good[:len(good)/3]...), 0xff, 0xd9)
	c := config(t, append(append([]byte{}, good...), broken...))
	c.Cameras["room"].Channels["live"] = server.Channel{Format: "h264", Encoder: "cpu"}
	_, log := serve(t, c)
	visit(t, "rtsp://"+c.Listen+"/room/live", 20)
	if skipped, again := log.count("picture skipped"), log.count("channel stopped"); skipped == 0 || again > 0 {
		t.Errorf("the log has %d pictures skipped and %d stops, want one of the first and none of the others", skipped, again)
	}
}
