package main

import (
	"image/color"
	"net"
	"os"
	"testing"
	"time"

	"github.com/hajimehoshi/ebiten/v2"

	"github.com/bstkhq/go-camcast/client"
	"github.com/bstkhq/go-camcast/server"
)

// stage runs the viewer that a test gives it and tells the colour of the middle of the
// window. Ebitengine runs one game, on the main goroutine, so the tests run on another.
type stage struct {
	ebiten.Game
	viewer  chan *viewer
	middles chan color.Color
	done    chan struct{}
}

func (s *stage) Update() error {
	select {
	case <-s.done:
		return ebiten.Termination
	case v := <-s.viewer:
		s.Game = v
	default:
	}
	if s.Game == nil {
		return nil
	}
	return s.Game.Update()
}

func (s *stage) Draw(window *ebiten.Image) {
	if s.Game == nil {
		return
	}
	s.Game.Draw(window)
	select {
	case s.middles <- window.At(window.Bounds().Dx()/2+20, window.Bounds().Dy()/2):
	default:
	}
}

func (s *stage) Layout(width, height int) (int, int) { return width, height }

var theatre = &stage{viewer: make(chan *viewer), middles: make(chan color.Color), done: make(chan struct{})}

func TestMain(m *testing.M) {
	code := make(chan int, 1)
	go func() {
		code <- m.Run()
		close(theatre.done)
	}()
	if err := ebiten.RunGame(theatre); err != nil {
		panic(err)
	}
	select {
	case code := <-code:
		os.Exit(code)
	default:
		panic("the window was closed before the tests ended")
	}
}

func TestTheViewerShowsTheCamera(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := l.Addr().String()
	_ = l.Close()
	cameras, err := server.Open(server.Config{
		Listen: listen, Transports: []string{"tcp"},
		Cameras: map[string]server.CameraConfig{"room": {
			Capture:  server.Capture{Device: "test:", Size: server.Size{Width: 640, Height: 360}, FPS: 30},
			Channels: map[string]server.Channel{"original": {Format: "jpeg"}},
		}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cameras.Close()
	camera, err := client.Open("rtsp://"+listen+"/room/original", client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer camera.Close()
	theatre.viewer <- &viewer{camera: camera}

	// The test picture is magenta right of its middle.
	late := time.After(20 * time.Second)
	for {
		select {
		case middle := <-theatre.middles:
			if r, g, b, _ := middle.RGBA(); r>>8 > 200 && g>>8 < 50 && b>>8 > 200 {
				return
			}
		case <-late:
			t.Fatalf("the camera is not in the window: %+v", camera.Stats())
		}
	}
}
