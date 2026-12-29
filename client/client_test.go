package client_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/pion/rtp"

	"github.com/bstkhq/go-camcast/client"
	"github.com/bstkhq/go-camcast/internal/video"
	"github.com/bstkhq/go-camcast/server"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// recording is a file of JPEGs of one colour, which plays as a camera.
func recording(t *testing.T, c color.Color) string {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, 320, 240))
	draw.Draw(m, m.Rect, image.NewUniform(c), image.Point{}, draw.Src)
	var picture bytes.Buffer
	if err := jpeg.Encode(&picture, m, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "camera.mjpg")
	if err := os.WriteFile(path, bytes.Repeat(picture.Bytes(), 3), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// places counts the addresses that this program's tests have used.
var places atomic.Int32

// place is an address and a first port that no other test uses, not even one of another
// program that runs these at the same time: each has an address of the computer's own, by its
// number, where a system allows it.
func place() (address string, port int) {
	id := os.Getpid()
	address = fmt.Sprintf("127.%d.%d.%d", 1+id>>16&0x7f, id>>8&0xff, id&0xff)
	if l, err := net.Listen("tcp", address+":0"); err != nil {
		address = "127.0.0.1"
	} else {
		_ = l.Close()
	}
	return address, 20000 + 4*int(places.Add(1))
}

func config(t *testing.T) server.Config {
	t.Helper()
	address, port := place()
	return server.Config{
		Listen: fmt.Sprintf("%s:%d", address, port), UDPPort: port,
		Cameras: map[string]server.CameraConfig{"room": {
			Capture: server.Capture{Device: "file:" + recording(t, color.RGBA{200, 40, 40, 255}), Size: server.Size{Width: 320, Height: 240}, FPS: 30},
			Channels: map[string]server.Channel{
				"original": {Format: "jpeg"},
				"h264":     {Format: "h264", Encoder: "cpu"},
				"h265":     {Format: "h265", Encoder: "cpu"},
			},
		}},
	}
}

func needFFmpeg(t *testing.T) {
	t.Helper()
	if err := video.Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
}

// serve opens a server whose camera gives pictures already.
func serve(t *testing.T, c server.Config) *server.Server {
	t.Helper()
	needFFmpeg(t)
	s, err := server.Open(c, quiet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	wait(t, "picture of the camera", func() bool {
		_, ok := s.Camera("room").Latest()
		return ok
	})
	return s
}

func watch(t *testing.T, address string, transport client.Transport) *client.Client {
	t.Helper()
	needFFmpeg(t)
	c, err := client.Open(address, client.Options{Transport: transport, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func wait(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("no %s in time", what)
}

func TestClientSeesWhatTheCameraSees(t *testing.T) {
	t.Parallel()
	served := config(t)
	serve(t, served)
	address := served.Listen
	for _, c := range []struct {
		channel   string
		transport client.Transport
	}{{"original", client.TCP}, {"original", client.UDP}, {"h264", client.TCP}, {"h264", client.UDP}, {"h265", client.TCP}, {"h265", client.UDP}} {
		t.Run(fmt.Sprint(c.channel, " ", c.transport), func(t *testing.T) {
			watcher := watch(t, "rtsp://"+address+"/room/"+c.channel, c.transport)
			var p client.Picture
			wait(t, "picture with its time", func() bool {
				var ok bool
				p, ok = watcher.Latest()
				return ok && !p.Captured.IsZero()
			})
			if p.Image.Rect.Size() != image.Pt(320, 240) {
				t.Errorf("size %v, want 320x240", p.Image.Rect)
			}
			if got := p.Image.RGBAAt(160, 120); !near(got, color.RGBA{200, 40, 40, 255}) {
				t.Errorf("colour %v, want the camera's red", got)
			}
			if delay := p.Ready.Sub(p.Captured); delay < 0 || delay > 2*time.Second {
				t.Errorf("ready %v after it was captured", delay)
			}
			if stats := watcher.Stats(); stats.Connections != 1 || stats.Pictures < p.Number || p.Number == 0 {
				t.Errorf("%+v after picture %d", stats, p.Number)
			}
		})
	}
}

func near(a, b color.RGBA) bool {
	for _, d := range []int{int(a.R) - int(b.R), int(a.G) - int(b.G), int(a.B) - int(b.B)} {
		if d < -12 || d > 12 {
			return false
		}
	}
	return true
}

func TestClientComesBackWhenTheServerDoes(t *testing.T) {
	t.Parallel()
	c := config(t)
	first := serve(t, c)
	watcher := watch(t, "rtsp://"+c.Listen+"/room/original", client.TCP)
	seeing := func() bool { _, ok := watcher.Latest(); return ok }
	wait(t, "picture", seeing)
	first.Close()
	wait(t, "end of the old picture", func() bool { return !seeing() })
	serve(t, c)
	start := time.Now()
	wait(t, "picture after the server came back", seeing)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("came back in %v, want under 5 s", took)
	}
}

// resting waits until so many more pictures have come during a rest, and checks that the
// client gives none.
func resting(t *testing.T, c *client.Client, more uint64) {
	t.Helper()
	before := c.Stats()
	wait(t, "pictures during the rest", func() bool {
		if _, ok := c.Latest(); ok {
			t.Fatal("a picture is given during a rest")
		}
		return c.Stats().Rested >= before.Rested+more
	})
	if after := c.Stats(); after.Pictures != before.Pictures {
		t.Errorf("%d pictures were given during the rest", after.Pictures-before.Pictures)
	}
}

func TestClientRestsAndGoesOn(t *testing.T) {
	t.Parallel()
	served := config(t)
	serve(t, served)
	for _, channel := range []string{"original", "h264", "h265"} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			watcher := watch(t, "rtsp://"+served.Listen+"/room/"+channel, client.TCP)
			watcher.Rest(true) // Before the first picture.
			resting(t, watcher, 3)
			for range 3 {
				began := time.Now()
				watcher.Rest(false)
				wait(t, "a picture after the rest", func() bool {
					p, ok := watcher.Latest()
					if ok && p.Ready.Before(began) {
						t.Fatal("the picture is from before")
					}
					return ok
				})
				watcher.Rest(true)
				resting(t, watcher, 3)
			}
			if stats := watcher.Stats(); stats.Connections != 1 || stats.Skipped > 0 || stats.LostPackets > 0 {
				t.Errorf("%+v, want one connection and nothing lost or skipped", stats)
			}
		})
	}
}

func TestARestEndsWithNoPictureThatIsDamaged(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"h264", "h265"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			address, camera := serveOther(t, file)
			watcher := watch(t, address, client.TCP)
			wait(t, "the connection", func() bool { return watcher.Stats().Connections == 1 })
			camera.send(t, untouched)
			var goroutines sync.WaitGroup
			ctx, cancel := context.WithCancel(t.Context())
			for i := range 2 {
				goroutines.Go(func() {
					for on := true; ctx.Err() == nil; on = !on {
						watcher.Rest(on)
						time.Sleep(time.Duration(30+20*i) * time.Millisecond)
					}
				})
			}
			var last uint64
			wait(t, "thirty pictures", func() bool {
				if p, ok := watcher.Latest(); ok && p.Number != last {
					last = p.Number
					if !shaded(p.Image) {
						t.Fatalf("picture %d has colour %v, which was not sent", p.Number, p.Image.RGBAAt(160, 90))
					}
				}
				return last > 0 && watcher.Stats().Pictures >= 30
			})
			cancel()
			goroutines.Wait()
			if stats := watcher.Stats(); stats.Rested == 0 || stats.Skipped > 0 || stats.LostPackets > 0 {
				t.Errorf("%+v, want some rested and none skipped", stats)
			}
		})
	}
}

// A picture takes its time to come: until the next one, if none of its packets is marked as its
// last, and in the decoder, if they come out of order. This rest is shorter.
func TestAPictureThatCameBeforeARestEndedIsNotGivenAfterIt(t *testing.T) {
	t.Parallel()
	const settle = 200 * time.Millisecond // For the pictures sent to get as far as they can.
	for name, c := range map[string]struct {
		file        string
		from, until int // The rest is from before one picture until before another.
		sent        int
		rested      uint64
	}{
		"on its way, before":     {"h264", 2, 2, 4, 1},
		"on its way, during":     {"h264", 1, 2, 4, 2},
		"in the decoder, before": {"reordered.h264", 3, 3, 7, 1},
		"in the decoder, during": {"reordered.h264", 0, 3, 7, 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			address, camera := serveOther(t, c.file)
			watcher := watch(t, address, client.TCP)
			wait(t, "the connection", func() bool { return watcher.Stats().Connections == 1 })
			camera.send(t, func(i int, packets []*rtp.Packet) []*rtp.Packet {
				if i == c.from {
					time.Sleep(settle)
					watcher.Rest(true)
				}
				if i == c.until {
					if c.until > c.from {
						time.Sleep(settle)
					}
					watcher.Rest(false)
				}
				if i >= c.sent {
					return nil
				}
				packets[len(packets)-1].Marker = c.file != "h264"
				return packets
			})
			wait(t, "another connection", func() bool { return watcher.Stats().Connections == 2 })
			// The last one is skipped: it never ended, or never came out of the decoder.
			want := client.Stats{Connections: 2, Pictures: uint64(c.sent) - c.rested - 1, Rested: c.rested, Skipped: 1}
			if stats := watcher.Stats(); stats != want {
				t.Errorf("%+v, want %+v", stats, want)
			}
		})
	}
}

func TestClientGoesOnRestingAfterAnotherConnection(t *testing.T) {
	t.Parallel()
	c := config(t)
	first := serve(t, c)
	watcher := watch(t, "rtsp://"+c.Listen+"/room/original", client.TCP)
	watcher.Rest(true)
	resting(t, watcher, 3)
	first.Close()
	serve(t, c)
	wait(t, "another connection", func() bool { return watcher.Stats().Connections >= 2 })
	resting(t, watcher, 3)
	watcher.Rest(false)
	wait(t, "a picture after the rest", func() bool { _, ok := watcher.Latest(); return ok })
}

func TestOpenRefusesWhatIsNoChannel(t *testing.T) {
	for address, options := range map[string]client.Options{
		"http://here/room/live":       {},
		"rtsp://here:65536/room/live": {},
		"rtsp://here:0/room/live":     {},
		"rtsp://127.0.0.1:8554:8555/": {},
		"rtsp://127.0.0.1:abc:8555/":  {},
		"rtsp://::1:8555/live":        {},
		"rtsp://127.0.0.1]:8555/live": {},
		"rtsp://here/room/live":       {Transport: 7},
	} {
		if c, err := client.Open(address, options); err == nil {
			c.Close()
			t.Errorf("%s with %+v was taken", address, options)
		}
	}
}

// other is an RTSP camera that is not of this library. It serves the flat pictures that the
// decoder's tests use, or nothing at all.
type other struct {
	stream *gortsplib.ServerStream
	media  *description.Media
	encode func([][]byte) ([]*rtp.Packet, error)
	sent   [][][]byte    // The units of each picture.
	waits  time.Duration // Before it answers that it plays.
}

func (o *other) OnDescribe(*gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, o.stream, nil
}

func (o *other) OnSetup(*gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, o.stream, nil
}

func (o *other) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	time.Sleep(o.waits)
	return &base.Response{StatusCode: base.StatusOK}, nil
}

// serveOther serves a format of video, h264 or h265, or sound alone.
func serveOther(t *testing.T, file string) (address string, camera *other) {
	t.Helper()
	camera = &other{}
	var video format.Format = &format.Opus{PayloadTyp: 96, ChannelCount: 2}
	kind := description.MediaTypeAudio
	if file != "sound" {
		kind = description.MediaTypeVideo
		video = camera.read(t, file)
	}
	camera.media = &description.Media{Type: kind, Formats: []format.Format{video}}
	host, port := place()
	listen := fmt.Sprintf("%s:%d", host, port)
	s := &gortsplib.Server{Handler: camera, RTSPAddress: listen, SenderReportPeriod: 100 * time.Millisecond}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	camera.stream = &gortsplib.ServerStream{Server: s, Desc: &description.Session{Medias: []*description.Media{camera.media}}}
	if err := camera.stream.Initialize(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(camera.stream.Close)
	return "rtsp://" + listen + "/live", camera
}

// read takes the pictures of a file apart. Their parameters go in the description alone.
// read takes the pictures of a file of a codec, or those in shades without a name.
func (o *other) read(t *testing.T, file string) format.Format {
	t.Helper()
	name, codec, ok := strings.Cut(file, ".")
	if !ok {
		name, codec = "shades", file
	}
	data, err := os.ReadFile("../internal/video/testdata/" + name + "." + codec)
	if err != nil {
		t.Fatal(err)
	}
	var units h264.AnnexB
	if err := units.Unmarshal(data); err != nil {
		t.Fatal(err)
	}
	parameters := map[byte][]byte{}
	for _, unit := range units {
		if kind := unit[0] & 31; codec == "h264" && kind > 5 {
			parameters[kind] = unit
		} else if kind := unit[0] >> 1 & 63; codec == "h265" && kind >= 32 {
			parameters[kind] = unit
		} else {
			o.sent = append(o.sent, [][]byte{unit})
		}
	}
	if codec == "h264" {
		f := &format.H264{PayloadTyp: 96, PacketizationMode: 1, SPS: parameters[7], PPS: parameters[8]}
		encoder, err := f.CreateEncoder()
		if err != nil {
			t.Fatal(err)
		}
		o.encode = encoder.Encode
		return f
	}
	f := &format.H265{PayloadTyp: 96, VPS: parameters[32], SPS: parameters[33], PPS: parameters[34]}
	encoder, err := f.CreateEncoder()
	if err != nil {
		t.Fatal(err)
	}
	o.encode = encoder.Encode
	return f
}

// parameters are those of the description.
func (o *other) parameters() [][]byte {
	if f, ok := o.media.Formats[0].(*format.H264); ok {
		return [][]byte{f.SPS, f.PPS}
	}
	f := o.media.Formats[0].(*format.H265)
	return [][]byte{f.VPS, f.SPS, f.PPS}
}

// send sends pictures without end, at 50 a second. Change may do anything to the packets of
// each one, or return none of them.
// It returns when the first one was captured.
func (o *other) send(t *testing.T, change func(i int, packets []*rtp.Packet) []*rtp.Packet) time.Time {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	start := time.Now()
	go func() {
		defer close(done)
		for i := 0; ctx.Err() == nil; i++ {
			packets, err := o.encode(o.sent[i%len(o.sent)])
			if err != nil {
				t.Error(err)
				return
			}
			captured := start.Add(time.Duration(i) * 20 * time.Millisecond)
			for _, packet := range change(i, packets) {
				packet.Timestamp = uint32(i * 1800)
				_ = o.stream.WritePacketRTPWithNTP(o.media, packet, captured)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	return start
}

func untouched(_ int, packets []*rtp.Packet) []*rtp.Packet { return packets }

// shaded reports whether the picture is one of those that were sent, whole.
func shaded(m *image.RGBA) bool {
	for i := range 5 {
		luma := 40 + 40*i
		grey := uint8((luma - 16) * 255 / 219)
		if near(m.RGBAAt(160, 90), color.RGBA{grey, grey, grey, 255}) && near(m.RGBAAt(5, 170), color.RGBA{grey, grey, grey, 255}) {
			return true
		}
	}
	return false
}

func TestClientWatchesOtherCameras(t *testing.T) {
	t.Parallel()
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			address, camera := serveOther(t, codec)
			watcher := watch(t, address, client.TCP)
			camera.send(t, untouched)
			wait(t, "thirty pictures", func() bool { return watcher.Stats().Pictures >= 30 })
			p, _ := watcher.Latest()
			if !shaded(p.Image) {
				t.Errorf("colour %v, which was not sent", p.Image.RGBAAt(160, 90))
			}
			if stats := watcher.Stats(); stats.LostPackets > 0 {
				t.Errorf("%+v, and nothing was lost", stats)
			}
		})
	}
}

func TestClientNeverPaintsAPictureWithoutTheOnesItNeeds(t *testing.T) {
	t.Parallel()
	address, camera := serveOther(t, "h265")
	watcher := watch(t, address, client.TCP)
	// Each tenth picture is whole. One is lost in the middle of each ten.
	camera.send(t, func(i int, packets []*rtp.Packet) []*rtp.Packet {
		if i%10 == 5 {
			return nil
		}
		return packets
	})
	var last uint64
	wait(t, "sixty pictures", func() bool {
		if p, ok := watcher.Latest(); ok && p.Number != last {
			last = p.Number
			if !shaded(p.Image) {
				t.Fatalf("picture %d has colour %v, which was not sent", p.Number, p.Image.RGBAAt(160, 90))
			}
		}
		return last >= 60
	})
	stats := watcher.Stats()
	if stats.LostPackets < 8 || stats.Skipped < 3*stats.LostPackets || stats.Connections != 1 {
		t.Errorf("%+v, want a packet lost and four pictures skipped in each ten", stats)
	}
}

func TestABrokenPictureIsSkippedWithThoseThatNeedIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		codec  string
		damage func(payload []byte) []byte
	}{
		"h264 cut": {"h264", func(p []byte) []byte { return p[:len(p)*3/4] }},
		"h265 cut": {"h265", func(p []byte) []byte { return p[:len(p)*3/4] }},
		// Parameters that say which they are and little more.
		"h264 parameters": {"h264", func([]byte) []byte { return []byte{0x68, 0xef} }},
		"h265 parameters": {"h265", func([]byte) []byte {
			return []byte{0x42, 1, 3, 1, 0x60, 0, 0, 3, 0, 0x90, 0, 0, 3, 0, 0, 3, 0, 0x3c, 0x40, 0}
		}},
		"h264 unreadable": {"h264", func([]byte) []byte { return []byte{0x18, 0, 9, 1} }},
		"h265 unreadable": {"h265", func([]byte) []byte { return []byte{0x60, 1, 0, 9, 1} }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			address, camera := serveOther(t, c.codec)
			watcher := watch(t, address, client.TCP)
			camera.send(t, func(i int, packets []*rtp.Packet) []*rtp.Packet {
				if i%10 == 5 {
					packets[0].Payload = c.damage(packets[0].Payload)
				}
				return packets
			})
			var last uint64
			wait(t, "fifty pictures", func() bool {
				if p, ok := watcher.Latest(); ok && p.Number != last {
					last = p.Number
					if !shaded(p.Image) {
						t.Fatalf("picture %d has colour %v, which was not sent", p.Number, p.Image.RGBAAt(160, 90))
					}
				}
				return last >= 50
			})
			if stats := watcher.Stats(); stats.LostPackets > 0 || stats.Skipped < 30 || stats.Skipped > stats.Pictures+15 {
				t.Errorf("%+v, want four or five of each ten skipped and nothing lost", stats)
			}
		})
	}
}

func TestBadParametersAreNeverTakenForGoodOnes(t *testing.T) {
	t.Parallel()
	bad4 := func() []byte { return []byte{0x68, 0xef} }
	bad5 := func() []byte {
		return []byte{0x42, 1, 3, 1, 0x60, 0, 0, 3, 0, 0x90, 0, 0, 3, 0, 0, 3, 0, 0x3c, 0x40, 0}
	}
	for name, c := range map[string]struct {
		codec             string
		bad               func() []byte
		order             []int // The pictures sent, -1 for the parameters, and others below.
		pictures, skipped uint64
	}{
		"h264 before one that needs others": {"h264", bad4, []int{0, -1, 2, 0, 0}, 3, 2},
		"h265 before one that needs others": {"h265", bad5, []int{0, -1, 2, 0, 0}, 3, 2},
		"h264 before a whole one":           {"h264", bad4, []int{0, -1, 0, 1, 0}, 4, 1},
		"h264 before another broken one":    {"h264", bad4, []int{0, -1, -2, 0, 0}, 3, 2},
		"h265 before another broken one":    {"h265", bad5, []int{0, -1, -3, 0, 0}, 3, 2},
		"h264 before one without its start": {"h264", bad4, []int{0, -1, -4, 0, 0}, 3, 2},
		"h264 before a whole one cut":       {"h264", bad4, []int{0, -1, -5, 0, 0}, 3, 2},
		"h264 before good ones":             {"h264", bad4, []int{0, -1, -7, 0, 0}, 3, 1},
		"h265 before good ones":             {"h265", bad5, []int{0, -1, -7, 0, 0}, 3, 1},
		"h264 before one with good ones":    {"h264", bad4, []int{0, -1, -6, 0, 0}, 4, 1},
		"h265 before one with good ones":    {"h265", bad5, []int{0, -1, -6, 0, 0}, 4, 1},
		"h264 good ones and one in need":    {"h264", bad4, []int{0, -1, -7, 2, 0}, 2, 2},
		"h264 a cut one and good ones":      {"h264", bad4, []int{0, -1, -5, -6, 0}, 3, 2},
		"h264 and good ones at the end":     {"h264", bad4, []int{0, -1, -7}, 1, 1},
		"h265 and good ones at the end":     {"h265", bad5, []int{0, -1, -7}, 1, 1},
		"h264 twice":                        {"h264", bad4, []int{0, -1, 0, -1, 2, 0}, 3, 3},
		"h265 twice":                        {"h265", bad5, []int{0, -1, 0, -1, 2, 0}, 3, 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			address, camera := serveOther(t, c.codec)
			watcher := watch(t, address, client.TCP)
			wait(t, "the connection", func() bool { return watcher.Stats().Connections == 1 })
			shades, good := camera.sent, camera.parameters()
			camera.sent = nil
			for _, i := range c.order {
				switch i {
				case -1:
					camera.sent = append(camera.sent, [][]byte{c.bad()})
				case -2:
					camera.sent = append(camera.sent, [][]byte{{0x18, 0, 9, 1}})
				case -3:
					camera.sent = append(camera.sent, [][]byte{{0x60, 1, 0, 9, 1}})
				case -4:
					camera.sent = append(camera.sent, [][]byte{{0x41, 0x48, 2}})
				case -6:
					camera.sent = append(camera.sent, slices.Concat(good, shades[0]))
				case -7:
					camera.sent = append(camera.sent, good)
				case -5:
					camera.sent = append(camera.sent, [][]byte{shades[0][0][:len(shades[0][0])/2]})
				default:
					camera.sent = append(camera.sent, shades[i])
				}
			}
			camera.send(t, func(i int, packets []*rtp.Packet) []*rtp.Packet {
				if i >= len(c.order) {
					return nil
				}
				return packets
			})
			wait(t, "all the pictures", func() bool {
				if p, ok := watcher.Latest(); ok && !shaded(p.Image) {
					t.Fatalf("picture %d has colour %v, which was not sent", p.Number, p.Image.RGBAAt(160, 90))
				}
				stats := watcher.Stats()
				return stats.Pictures+stats.Skipped >= c.pictures+c.skipped
			})
			if stats := watcher.Stats(); stats.Pictures != c.pictures || stats.Skipped != c.skipped {
				t.Errorf("%+v, want %d pictures and %d skipped", stats, c.pictures, c.skipped)
			}
		})
	}
}

func TestAPictureThatWasOnItsWayAsTheConnectionEndedIsCounted(t *testing.T) {
	t.Parallel()
	address, camera := serveOther(t, "h264")
	watcher := watch(t, address, client.TCP)
	wait(t, "the connection", func() bool { return watcher.Stats().Connections == 1 })
	camera.send(t, func(i int, packets []*rtp.Packet) []*rtp.Packet {
		if i > 3 {
			return nil
		}
		packets[len(packets)-1].Marker = i < 3 // Nobody knows whether the last one goes on.
		return packets
	})
	wait(t, "another connection", func() bool { return watcher.Stats().Connections == 2 })
	if stats := watcher.Stats(); stats.Pictures != 3 || stats.Skipped != 1 {
		t.Errorf("%+v, want three pictures and one skipped", stats)
	}
}

func TestAPictureThatNeverComesOutOfTheDecoderIsCounted(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		last    [][][]byte
		skipped uint64
	}{
		"as the connection ends": {nil, 1},
		"before a broken one":    {[][][]byte{{{0x65, 0x80}}}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			address, camera := serveOther(t, "reordered.h264")
			camera.sent = append(camera.sent, c.last...)
			watcher := watch(t, address, client.TCP)
			wait(t, "the connection", func() bool { return watcher.Stats().Connections == 1 })
			camera.send(t, func(i int, packets []*rtp.Packet) []*rtp.Packet {
				if i >= len(camera.sent) {
					return nil
				}
				return packets
			})
			wait(t, "another connection", func() bool { return watcher.Stats().Connections == 2 })
			if stats := watcher.Stats(); stats.Pictures != 6 || stats.Skipped != c.skipped {
				t.Errorf("%+v, want six pictures and %d skipped", stats, c.skipped)
			}
		})
	}
}

// The file has twenty of the same pictures. Those at 5 and 13 are whole, and the three after each
// need others from before it, as they are seen before it too:
//
//	ffmpeg -f lavfi -i "color=black:s=320x180:r=30,geq=lum='40+40*mod(N,5)':cb=128:cr=128" \
//	  -frames:v 20 -pix_fmt yuv420p -c:v libx265 -x265-params \
//	  bframes=3:b-adapt=0:keyint=8:min-keyint=8:open-gop=1:scenecut=0:info=0 open.h265
func TestWhatNeedsPicturesFromBeforeAWholeOneIsNotPaintedWithoutThem(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		from, lost        int
		pictures, skipped uint64
	}{
		// Two are in the decoder as the connection ends.
		"nothing lost":          {0, -1, 11, 2},
		"one lost before it":    {0, 3, 6, 6},
		"it is the first there": {5, -1, 3, 5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			address, camera := serveOther(t, "open.h265")
			camera.sent = camera.sent[c.from:13]
			watcher := watch(t, address, client.TCP)
			wait(t, "the connection", func() bool { return watcher.Stats().Connections == 1 })
			camera.send(t, func(i int, packets []*rtp.Packet) []*rtp.Packet {
				if i >= len(camera.sent) || i == c.lost {
					return nil
				}
				return packets
			})
			wait(t, "another connection", func() bool { return watcher.Stats().Connections == 2 })
			if stats := watcher.Stats(); stats.Pictures != c.pictures || stats.Skipped != c.skipped {
				t.Errorf("%+v, want %d pictures and %d skipped", stats, c.pictures, c.skipped)
			}
		})
	}
}

func TestAPictureHasItsOwnTimeWhenTheNextOneEndsIt(t *testing.T) {
	t.Parallel()
	address, camera := serveOther(t, "h264")
	watcher := watch(t, address, client.TCP)
	began := camera.send(t, func(_ int, packets []*rtp.Packet) []*rtp.Packet {
		for _, p := range packets {
			p.Marker = false
		}
		return packets
	})
	for range 20 {
		var p client.Picture
		wait(t, "picture with its time", func() bool {
			var ok bool
			p, ok = watcher.Latest()
			return ok && !p.Captured.IsZero()
		})
		// Picture i has the shade i of five, and was captured 20 ms after the one before.
		number := int(p.Captured.Sub(began)/time.Millisecond+10) / 20
		luma := 40 + 40*(number%5)
		if grey := uint8((luma - 16) * 255 / 219); !near(p.Image.RGBAAt(160, 90), color.RGBA{grey, grey, grey, 255}) {
			t.Fatalf("picture %d by its time has colour %v, want %d", number, p.Image.RGBAAt(160, 90), grey)
		}
		time.Sleep(23 * time.Millisecond)
	}
}

func TestClientWaitsForAWholePictureForAsLongAsOthersCome(t *testing.T) {
	t.Parallel()
	address, camera := serveOther(t, "h264")
	watcher := watch(t, address, client.TCP)
	// The whole ones, each fifth, are lost for longer than a channel may be silent.
	const back = 200
	camera.send(t, func(i int, packets []*rtp.Packet) []*rtp.Packet {
		if i%5 == 0 && 0 < i && i < back {
			return nil
		}
		return packets
	})
	wait(t, "pictures again", func() bool { return watcher.Stats().Pictures >= 20 })
	if stats := watcher.Stats(); stats.Connections != 1 || stats.Skipped < back/2 {
		t.Errorf("%+v, want more than %d skipped and the first connection still", stats, back/2)
	}
}

func TestClientWaitsForAServerThatHasNoGoodPictureYet(t *testing.T) {
	t.Parallel()
	address, camera := serveOther(t, "h264")
	camera.waits = 5 * time.Second // The most that this library's server takes.
	watcher := watch(t, address, client.TCP)
	camera.send(t, untouched)
	wait(t, "a picture", func() bool { return watcher.Stats().Pictures > 0 })
	if n := watcher.Stats().Connections; n != 1 {
		t.Errorf("%d connections, want 1", n)
	}
}

func TestClientConnectsAgainToASilentChannel(t *testing.T) {
	t.Parallel()
	address, camera := serveOther(t, "h264")
	watcher := watch(t, address, client.TCP)
	wait(t, "second connection", func() bool { return watcher.Stats().Connections >= 2 })
	if _, ok := watcher.Latest(); ok {
		t.Error("a picture of a channel that gives none")
	}
	camera.send(t, untouched)
	wait(t, "picture once there is one", func() bool { _, ok := watcher.Latest(); return ok })
}

func TestClientSaysWhyItSeesNothing(t *testing.T) {
	t.Parallel()
	address, _ := serveOther(t, "sound")
	watch(t, address, client.TCP).Close() // It skips the test without FFmpeg.
	log := &journal{}
	c, err := client.Open(address, client.Options{Log: slog.New(slog.NewTextHandler(log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	wait(t, "reason in the log", func() bool { return log.count("no video in jpeg, h264 or h265") > 0 })
	time.Sleep(1200 * time.Millisecond) // It has tried twice more.
	if said := log.count("camera lost"); said != 1 {
		t.Errorf("the same reason %d times in the log, want once", said)
	}
}

// journal keeps what a client logs.
type journal struct {
	mu   sync.Mutex
	text strings.Builder
}

func (j *journal) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.text.Write(p)
}

func (j *journal) count(words string) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return strings.Count(j.text.String(), words)
}
