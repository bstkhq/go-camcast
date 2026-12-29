// Command server is a program that uses a camera and shares it at the same time. With no
// camera at hand it shows a test picture that moves:
//
//	go run ./examples/server
//	ffplay rtsp://127.0.0.1:8554/room/live
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/bstkhq/go-camcast/server"
)

func main() {
	device := flag.String("device", "test:", "webcam: /dev/video0 on Linux, its name on Windows, or test: for a test picture")
	listen := flag.String("listen", "127.0.0.1:8554", "address to share it on")
	encoder := flag.String("encoder", "auto", "what compresses the live channel: auto, gpu or cpu")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, *device, *listen, *encoder); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, device, listen, encoder string) error {
	cameras, err := server.Open(server.Config{
		Listen: listen,
		Cameras: map[string]server.CameraConfig{"room": {
			Capture: server.Capture{Device: device, Size: server.Size{Width: 1280, Height: 720}, FPS: 30},
			Channels: map[string]server.Channel{
				"original": {Format: "jpeg"},
				"live":     {Format: "h264", Encoder: encoder},
			},
		}},
	}, nil)
	if err != nil {
		return err
	}
	defer cameras.Close()
	fmt.Printf("watch it at rtsp://%s/room/original or /room/live\n", listen)

	// The program has the pictures too, whoever watches. This one only counts them. One that
	// takes longer than the camera misses those that it has no time for.
	pictures, size := 0, 0
	for frame := range cameras.Camera("room").Subscribe(ctx, 1) {
		if pictures, size = pictures+1, size+len(frame.JPEG); pictures == 10*frame.FPS {
			fmt.Printf("%d pictures of %d KB\n", pictures, size/pictures/1000)
			pictures, size = 0, 0
		}
	}
	return nil
}
