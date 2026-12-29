package client

import (
	"slices"
	"sync"
	"time"

	"github.com/bstkhq/go-camcast/internal/video"
)

// compressed is a picture on its way to the decoder.
type compressed struct {
	data     []byte
	whole    bool // It needs no other picture.
	captured time.Time
}

// queue holds the pictures the decoder has not taken. Each JPEG is whole, so only the
// newest one waits. The others need all since the last whole one, so when one is missing
// the rest wait for the next whole one instead of painting rubbish.
type queue struct {
	room  int
	ready chan struct{} // Holds one when there is something to take.

	mu      sync.Mutex
	waiting []compressed
	lost    bool
}

func newQueue(codec video.Codec) *queue {
	q := &queue{room: 30, lost: true, ready: make(chan struct{}, 1)}
	if codec == video.JPEG {
		q.room = 1
	}
	return q
}

// push adds a picture and returns how many are skipped for it.
func (q *queue) push(p compressed) (skipped int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.lost && !p.whole {
		return 1
	}
	if len(q.waiting) >= q.room {
		skipped = len(q.waiting)
		q.waiting = q.waiting[:0]
		if !p.whole {
			q.lost = true
			return skipped + 1
		}
	}
	q.lost = false
	q.waiting = append(q.waiting, p)
	select {
	case q.ready <- struct{}{}:
	default:
	}
	return skipped
}

// broken says that a picture is missing after the ones that wait.
func (q *queue) broken() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.lost = true
}

// spoiled says that the last picture taken could not be painted. Those that wait and need it
// are skipped, and it returns how many.
func (q *queue) spoiled() (skipped int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	next := slices.IndexFunc(q.waiting, func(p compressed) bool { return p.whole })
	if next < 0 {
		next, q.lost = len(q.waiting), true
	}
	q.waiting = slices.Delete(q.waiting, 0, next)
	return next
}

func (q *queue) pop() (compressed, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.waiting) == 0 {
		return compressed{}, false
	}
	p := q.waiting[0]
	q.waiting = slices.Delete(q.waiting, 0, 1)
	return p, true
}
