package server_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"github.com/bstkhq/go-camcast/server"
)

// picture is a JPEG with a slope of colour.
func picture(t *testing.T, width, height int) []byte {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			m.Set(x, y, color.RGBA{uint8(x), uint8(y), uint8(x + y), 255})
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, m, nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// recording is a file of the picture, which plays as a camera.
func recording(t *testing.T, picture []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "camera.mjpg")
	if err := os.WriteFile(path, bytes.Repeat(picture, 3), 0o600); err != nil {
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

func config(t *testing.T, picture []byte) server.Config {
	t.Helper()
	address, port := place()
	return server.Config{
		Listen: fmt.Sprintf("%s:%d", address, port), UDPPort: port,
		Cameras: map[string]server.CameraConfig{"room": {
			Capture:  server.Capture{Device: "file:" + recording(t, picture), Size: server.Size{Width: 320, Height: 240}, FPS: 30},
			Channels: map[string]server.Channel{"original": {Format: "jpeg"}},
		}},
	}
}

// journal keeps what a server logs.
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

// serve shares cameras that already give pictures, as one may take seconds to open.
func serve(t *testing.T, c server.Config) (*server.Server, *journal) {
	t.Helper()
	s, log := open(t, c)
	for name := range c.Cameras {
		wait(t, "picture of the camera", func() bool {
			_, ok := s.Camera(name).Latest()
			return ok
		})
	}
	return s, log
}

func open(t *testing.T, c server.Config) (*server.Server, *journal) {
	t.Helper()
	log := &journal{}
	s, err := server.Open(c, slog.New(slog.NewTextHandler(log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, log
}

// player is a viewer as any other program is, with no help of this library.
type player struct {
	*gortsplib.Client
	pictures chan []byte
}

func play(address string, protocol gortsplib.Protocol) (*player, error) {
	url, err := base.ParseURL(address)
	if err != nil {
		return nil, err
	}
	p := &player{&gortsplib.Client{Scheme: url.Scheme, Host: url.Host, Protocol: &protocol}, make(chan []byte, 100)}
	if err := p.Start(); err != nil {
		return nil, err
	}
	if err := p.watch(url); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

func (p *player) watch(url *base.URL) error {
	session, _, err := p.Describe(url)
	if err != nil {
		return err
	}
	var video *format.MJPEG
	media := session.FindFormat(&video)
	decoder, err := video.CreateDecoder()
	if err != nil {
		return err
	}
	if _, err := p.Setup(session.BaseURL, media, 0, 0); err != nil {
		return err
	}
	p.OnPacketRTP(media, video, func(packet *rtp.Packet) {
		if picture, err := decoder.Decode(packet); err == nil {
			select {
			case p.pictures <- picture:
			default:
			}
		}
	})
	_, err = p.Play(nil)
	return err
}

// next is the next picture that comes.
func (p *player) next(t *testing.T) []byte {
	t.Helper()
	select {
	case picture := <-p.pictures:
		return picture
	case <-time.After(15 * time.Second):
		t.Fatal("no picture in time")
		return nil
	}
}

// watch plays the channel as soon as the server answers.
func watch(t *testing.T, address string, protocol gortsplib.Protocol) *player {
	t.Helper()
	p, err := play(address, protocol)
	for start := time.Now(); err != nil; p, err = play(address, protocol) {
		if time.Since(start) > 15*time.Second {
			t.Fatalf("no answer from %s in time: %v", address, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Cleanup(p.Close)
	return p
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

func pixels(t *testing.T, data []byte) *image.YCbCr {
	t.Helper()
	m, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return m.(*image.YCbCr)
}

func TestSeveralViewersGetTheCamerasOwnPictures(t *testing.T) {
	t.Parallel()
	camera := picture(t, 320, 240)
	c := config(t, camera)
	_, log := serve(t, c)
	address := "rtsp://" + c.Listen + "/room/original"
	want := pixels(t, camera)
	players := []*player{watch(t, address, gortsplib.ProtocolTCP), watch(t, address, gortsplib.ProtocolTCP), watch(t, address, gortsplib.ProtocolUDP)}
	for i, p := range players {
		for range 5 {
			if got := pixels(t, p.next(t)); !bytes.Equal(got.Y, want.Y) || !bytes.Equal(got.Cb, want.Cb) || !bytes.Equal(got.Cr, want.Cr) {
				t.Fatalf("viewer %d gets a picture that is not the camera's", i)
			}
		}
	}
	if came := log.count("viewer came"); came != 3 {
		t.Errorf("%d viewers in the log, want 3", came)
	}
	for _, p := range players {
		p.Close()
	}
	wait(t, "goodbye of the three in the log", func() bool { return log.count("viewer left") == 3 && log.count("watching=0") == 1 })
}

func TestTheProgramHasItsPicturesWithoutRTSP(t *testing.T) {
	t.Parallel()
	c := config(t, picture(t, 320, 240))
	busy, err := net.Listen("tcp", c.Listen)
	if err != nil {
		t.Fatal(err)
	}
	s, log := serve(t, c)
	frames := s.Camera("room").Subscribe(t.Context(), 1)
	for last := time.Now(); time.Since(last) < 1500*time.Millisecond; {
		if f := <-frames; f.FPS != 30 || len(f.JPEG) == 0 {
			t.Fatalf("a picture of %d bytes at %d a second", len(f.JPEG), f.FPS)
		}
	}
	if _, ok := s.Camera("room").Latest(); !ok {
		t.Error("no newest picture while the port is busy")
	}
	if said := log.count("RTSP stopped"); said != 1 {
		t.Errorf("the log says %d times that RTSP does not work, want once", said)
	}
	if err := busy.Close(); err != nil {
		t.Fatal(err)
	}
	watch(t, "rtsp://"+c.Listen+"/room/original", gortsplib.ProtocolTCP).next(t)
}

func TestAPasswordIsAskedOnlyWithUsers(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("there are no users files on Windows")
	}
	c := config(t, picture(t, 320, 240))
	c.UsersFile = filepath.Join(t.TempDir(), "users.yml")
	if err := os.WriteFile(c.UsersFile, []byte("ana: right\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, log := serve(t, c)
	watch(t, "rtsp://ana:right@"+c.Listen+"/room/original", gortsplib.ProtocolTCP).next(t)
	if log.count("user=ana") != 1 {
		t.Error("the log does not say who came")
	}
	for _, who := range []string{"", "ana:wrong@", "eva:right@"} {
		if p, err := play("rtsp://"+who+c.Listen+"/room/original", gortsplib.ProtocolTCP); err == nil {
			p.Close()
			t.Errorf("%q came in", who)
		}
	}
}

func TestOnlyWhatIsConfiguredIsServed(t *testing.T) {
	t.Parallel()
	c := config(t, picture(t, 320, 240))
	c.Transports = []string{"udp"}
	serve(t, c)
	watch(t, "rtsp://"+c.Listen+"/room/original", gortsplib.ProtocolUDP).next(t)
	if p, err := play("rtsp://"+c.Listen+"/room/other", gortsplib.ProtocolUDP); err == nil {
		p.Close()
		t.Error("a channel that is not there plays")
	}
	if p, err := play("rtsp://"+c.Listen+"/room/original", gortsplib.ProtocolTCP); err == nil {
		p.Close()
		t.Error("it plays over TCP, which is off")
	}
}

func TestAStuckViewerHoldsNobodyBack(t *testing.T) {
	t.Parallel()
	// Large and rough pictures, so that what a viewer does not read soon fills its queue.
	m := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	noise := rand.New(rand.NewPCG(1, 2))
	for i := range m.Pix {
		m.Pix[i] = byte(noise.Uint32())
	}
	var rough bytes.Buffer
	if err := jpeg.Encode(&rough, m, nil); err != nil {
		t.Fatal(err)
	}
	c := config(t, rough.Bytes())
	s, log := serve(t, c)
	stuck, err := net.Dial("tcp", c.Listen)
	for start := time.Now(); err != nil && time.Since(start) < 5*time.Second; stuck, err = net.Dial("tcp", c.Listen) {
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stuck.Close() }()
	// It asks for the pictures and never reads them.
	address := "rtsp://" + c.Listen + "/room/original"
	session := ""
	for i, request := range []string{
		"SETUP " + address + "/trackID=0 RTSP/1.0\r\nCSeq: 1\r\nTransport: RTP/AVP/TCP;unicast;interleaved=0-1\r\n",
		"PLAY " + address + " RTSP/1.0\r\nCSeq: 2\r\n",
	} {
		if _, err := fmt.Fprintf(stuck, "%s%s\r\n", request, session); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			break
		}
		answer := make([]byte, 4096)
		n, err := stuck.Read(answer)
		if err != nil {
			t.Fatal(err)
		}
		_, after, _ := strings.Cut(string(answer[:n]), "Session: ")
		id, _, _ := strings.Cut(after, "\r\n")
		id, _, _ = strings.Cut(id, ";")
		session = "Session: " + id + "\r\n"
	}
	wait(t, "stuck viewer", func() bool { return log.count("viewer came") == 1 })
	other := watch(t, address, gortsplib.ProtocolTCP)
	frames := s.Camera("room").Subscribe(t.Context(), 1)
	start := time.Now()
	for range 60 {
		other.next(t)
		<-frames
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("60 pictures in %v, want about 2 s", took)
	}
}

func TestAViewerMayPause(t *testing.T) {
	t.Parallel()
	c := config(t, picture(t, 320, 240))
	_, log := serve(t, c)
	p := watch(t, "rtsp://"+c.Listen+"/room/original", gortsplib.ProtocolTCP)
	p.next(t)
	if _, err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	if log.count("reason=paused") != 1 {
		t.Error("a viewer that paused still counts")
	}
	for len(p.pictures) > 0 {
		<-p.pictures
	}
	if _, err := p.Play(nil); err != nil {
		t.Fatal(err)
	}
	p.next(t)
}

func TestASlowReaderKeepsTheNewestPicture(t *testing.T) {
	t.Parallel()
	s, _ := serve(t, config(t, picture(t, 320, 240)))
	frames := s.Camera("room").Subscribe(t.Context(), 1)
	<-frames
	time.Sleep(500 * time.Millisecond)
	if f := <-frames; time.Since(f.Captured) > 200*time.Millisecond {
		t.Errorf("a picture of %v ago, want the newest", time.Since(f.Captured))
	}
}

func TestACameraThatComesLaterIsSeen(t *testing.T) {
	t.Parallel()
	c := config(t, picture(t, 320, 240))
	path := strings.TrimPrefix(c.Cameras["room"].Capture.Device, "file:")
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatal(err)
	}
	s, log := open(t, c)
	p := watch(t, "rtsp://"+c.Listen+"/room/original", gortsplib.ProtocolTCP)
	wait(t, "word of the camera", func() bool { return log.count("camera lost") > 0 })
	time.Sleep(1500 * time.Millisecond) // It tries again meanwhile.
	if _, ok := s.Camera("room").Latest(); ok || len(p.pictures) > 0 {
		t.Error("a picture without a camera")
	}
	if lost := log.count("camera lost"); lost != 1 {
		t.Errorf("the log says %d times that there is no camera, want once", lost)
	}
	if err := os.Rename(path+".away", path); err != nil {
		t.Fatal(err)
	}
	p.next(t)
}

func TestAPictureThatRTPCannotCarryIsForTheProgramAlone(t *testing.T) {
	t.Parallel()
	c := config(t, picture(t, 60, 48))
	s, log := serve(t, c)
	p := watch(t, "rtsp://"+c.Listen+"/room/original", gortsplib.ProtocolTCP)
	frames := s.Camera("room").Subscribe(t.Context(), 1)
	wait(t, "reason in the log", func() bool { return log.count("multiples of 8") > 0 })
	for range 10 {
		<-frames
	}
	if said := log.count("multiples of 8"); said != 1 || len(p.pictures) > 0 {
		t.Errorf("the reason was said %d times, want once, and %d pictures left", said, len(p.pictures))
	}
}

func TestCloseLetsEverythingGo(t *testing.T) {
	t.Parallel()
	c := config(t, picture(t, 320, 240))
	s, err := server.Open(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Camera("other") != nil {
		t.Error("a camera that is not there")
	}
	frames := s.Camera("room").Subscribe(context.Background(), 1)
	watch(t, "rtsp://"+c.Listen+"/room/original", gortsplib.ProtocolTCP).next(t)
	s.Close()
	for range frames { // It ends only if the subscription does.
	}
	again, err := net.Listen("tcp", c.Listen)
	if err != nil {
		t.Fatal("the port is still taken:", err)
	}
	_ = again.Close()
}
