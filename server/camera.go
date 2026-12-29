package server

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/bstkhq/go-camcast/internal/capture"
)

// retry is how long the server waits before it tries again what failed.
const retry = time.Second

// Frame is a picture as the camera gave it. JPEG is shared by all who got it, so it is
// for reading only, and stays valid for as long as it is held.
type Frame struct {
	JPEG []byte
	// Captured is when the computer had the picture from the camera.
	Captured time.Time
	// FPS is the rate the camera was opened at.
	FPS int
}

// Camera is an open camera. It opens again on its own when it fails.
type Camera struct {
	name   string
	source capture.Source
	log    *slog.Logger
	closed context.Context

	mu          sync.Mutex
	latest      Frame
	subscribers map[chan Frame]struct{}
}

// newCamera returns a camera that works, once run, until ctx ends.
func newCamera(ctx context.Context, name string, c Capture, log *slog.Logger) *Camera {
	return &Camera{
		name:        name,
		source:      capture.Source{Device: c.Device, Width: c.Size.Width, Height: c.Size.Height, FPS: c.FPS},
		log:         log.With("camera", name),
		closed:      ctx,
		subscribers: map[chan Frame]struct{}{},
	}
}

// Latest returns the newest picture, if the camera gave one within the last second.
func (c *Camera) Latest() (Frame, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest, time.Since(c.latest.Captured) < time.Second
}

// Subscribe returns each picture from now on, until ctx ends or the server closes, and then
// the channel closes. The camera waits for nobody: with buffer pictures unread, the oldest
// one is dropped.
func (c *Camera) Subscribe(ctx context.Context, buffer int) <-chan Frame {
	frames := make(chan Frame, max(buffer, 1))
	c.mu.Lock()
	c.subscribers[frames] = struct{}{}
	c.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	forget := context.AfterFunc(c.closed, cancel)
	context.AfterFunc(ctx, func() {
		forget()
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.subscribers, frames)
		close(frames)
	})
	return frames
}

func (c *Camera) deliver(f Frame) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.latest = f
	for frames := range c.subscribers {
		push(frames, f)
	}
}

// push puts f in frames, in the place of the oldest one if there is no room. Only one
// goroutine may push.
func push(frames chan Frame, f Frame) {
	for {
		select {
		case frames <- f:
			return
		default:
		}
		select {
		case <-frames:
		default:
		}
	}
}

func (c *Camera) run() {
	ctx := c.closed
	for silent := false; ctx.Err() == nil; {
		open := false
		err := c.source.Run(ctx, func(jpeg []byte, captured time.Time) {
			if !open {
				open, silent = true, false
				c.log.Info("camera open")
			}
			c.deliver(Frame{jpeg, captured, c.source.FPS})
		})
		if !silent && ctx.Err() == nil {
			c.log.Error("camera lost, trying each second", "error", err)
			silent = true
		}
		sleep(ctx, retry)
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
