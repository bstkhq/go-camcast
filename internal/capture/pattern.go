package capture

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"runtime"
	"sync"
)

// bars are the colours of the test picture, from left to right.
var bars = []color.RGBA{
	{235, 235, 235, 255}, {235, 235, 16, 255}, {16, 235, 235, 255}, {16, 235, 16, 255},
	{235, 16, 235, 255}, {235, 16, 16, 255}, {16, 16, 235, 255}, {16, 16, 16, 255},
}

// drawers is the most pictures drawn at once, each of up to 60 MB before it is compressed.
const drawers = 8

// steps is the fewest pictures in which the ball goes round.
const steps = 8

// pattern returns a test picture, for whoever has no camera at hand: a ball goes round once
// over bars of colour, and ends where it began. It takes a second, or longer at a low rate.
// When ctx ends it draws no more.
func pattern(ctx context.Context, width, height, fps int) ([][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	still := image.NewRGBA(image.Rect(0, 0, width, height))
	for i, c := range bars {
		bar := image.Rect(i*width/len(bars), 0, (i+1)*width/len(bars), height)
		draw.Draw(still, bar, image.NewUniform(c), image.Point{}, draw.Src)
	}
	pictures := make([][]byte, max(fps, steps))
	failures := make([]error, len(pictures))
	turn := make(chan struct{}, min(runtime.GOMAXPROCS(0), drawers))
	var workers sync.WaitGroup
	for i := range pictures {
		workers.Go(func() {
			turn <- struct{}{}
			defer func() { <-turn }()
			if failures[i] = ctx.Err(); failures[i] != nil {
				return
			}
			pictures[i], failures[i] = withBall(still, float64(i)/float64(len(pictures)))
		})
	}
	workers.Wait()
	for _, err := range failures {
		if err != nil {
			return nil, err
		}
	}
	return pictures, nil
}

// withBall is the still picture with the ball at a part of its round, from 0 to 1.
func withBall(still *image.RGBA, round float64) ([]byte, error) {
	m := image.NewRGBA(still.Rect)
	copy(m.Pix, still.Pix)
	size := float64(min(m.Rect.Dx(), m.Rect.Dy()))
	sin, cos := math.Sincos(2 * math.Pi * round)
	x, y, radius := float64(m.Rect.Dx())/2+sin*size/3, float64(m.Rect.Dy())/2-cos*size/3, size/12
	for row := max(0, int(y-radius)); row < min(m.Rect.Dy(), int(y+radius)+1); row++ {
		for column := max(0, int(x-radius)); column < min(m.Rect.Dx(), int(x+radius)+1); column++ {
			if math.Hypot(float64(column)-x, float64(row)-y) <= radius {
				m.SetRGBA(column, row, color.RGBA{255, 128, 0, 255})
			}
		}
	}
	var out bytes.Buffer
	err := jpeg.Encode(&out, m, &jpeg.Options{Quality: 90})
	return out.Bytes(), err
}
