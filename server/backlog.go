package server

import (
	"slices"
	"time"
)

const (
	// waiting is how many pictures may wait for the one that is being sent. A computer that
	// stops for a moment sends them all when it goes on.
	waiting = 6
	// remembered is how many pictures tell whether a computer is slow. A stop shorter than
	// half of them does not.
	remembered = 21
)

// backlog chooses what a channel sends of the pictures that wait. After a stop it sends them
// all, faster than they come, until none waits. A computer that takes longer for a picture
// than the camera would never catch up, so it always sends the newest one.
type backlog struct {
	every time.Duration // Between two pictures of the channel.
	took  []time.Duration
}

// sent takes note of how long the last picture took to compress and send.
func (b *backlog) sent(took time.Duration) {
	if b.took = append(b.took, took); len(b.took) > remembered {
		b.took = b.took[1:]
	}
}

func (b *backlog) slow() bool {
	if len(b.took) < remembered {
		return false
	}
	usual := slices.Sorted(slices.Values(b.took))[remembered/2]
	return usual > b.every*9/10
}

// next returns the picture to send after f was taken from frames.
func (b *backlog) next(f Frame, frames <-chan Frame) Frame {
	if full := len(frames) >= cap(frames)-1; !full && !b.slow() {
		return f
	}
	for len(frames) > 0 {
		newer, ok := <-frames
		if !ok {
			break
		}
		f = newer
	}
	return f
}
