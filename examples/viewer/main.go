// Command viewer shows a channel in a window, with Ebitengine:
//
//	go run . rtsp://127.0.0.1:8554/room/original
package main

import (
	"cmp"
	"flag"
	"log"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/ebitenutil"

	"github.com/bstkhq/go-camcast/client"
)

func main() {
	flag.Parse()
	if err := run(cmp.Or(flag.Arg(0), "rtsp://127.0.0.1:8554/room/original")); err != nil {
		log.Fatal(err)
	}
}

func run(address string) error {
	camera, err := client.Open(address, client.Options{})
	if err != nil {
		return err
	}
	defer camera.Close()
	ebiten.SetWindowTitle("go-camcast") // The address may have a password.
	ebiten.SetWindowSize(960, 540)
	ebiten.SetWindowResizingMode(ebiten.WindowResizingModeEnabled)
	return ebiten.RunGame(&viewer{camera: camera})
}

// viewer is a game that shows the newest picture of a camera.
type viewer struct {
	camera *client.Client
	shown  uint64
	screen *ebiten.Image // The picture, or nil with none to show.
}

// Update takes the newest picture. It never waits for one.
func (v *viewer) Update() error {
	p, ok := v.camera.Latest()
	if !ok {
		v.screen = nil
		return nil
	}
	if v.screen != nil && p.Number == v.shown {
		return nil
	}
	if size := p.Image.Rect.Size(); v.screen == nil || v.screen.Bounds().Size() != size {
		v.screen = ebiten.NewImage(size.X, size.Y)
	}
	v.screen.WritePixels(p.Image.Pix)
	v.shown = p.Number
	return nil
}

// Draw fits the picture in the window.
func (v *viewer) Draw(window *ebiten.Image) {
	if v.screen == nil {
		ebitenutil.DebugPrint(window, "waiting for the camera")
		return
	}
	from, to := v.screen.Bounds().Size(), window.Bounds().Size()
	scale := min(float64(to.X)/float64(from.X), float64(to.Y)/float64(from.Y))
	options := &ebiten.DrawImageOptions{Filter: ebiten.FilterLinear}
	options.GeoM.Scale(scale, scale)
	options.GeoM.Translate((float64(to.X)-scale*float64(from.X))/2, (float64(to.Y)-scale*float64(from.Y))/2)
	window.DrawImage(v.screen, options)
}

// Layout draws at the window's own size.
func (v *viewer) Layout(width, height int) (int, int) { return width, height }
