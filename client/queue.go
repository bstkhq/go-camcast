package client

import (
	"slices"
	"sync"
	"time"

	"github.com/bstkhq/go-camcast/internal/video"
)

// compressed is a picture on its way to the decoder.
type compressed struct {
	arrived
	captured time.Time
}

// queue holds the pictures the decoder has not taken. Each JPEG is whole, so only the
// newest one waits. The others need all since the last whole one, so when one is missing
// the rest wait for the next whole one instead of painting rubbish.
type queue struct {
	room  int
	came  chan struct{} // Holds one when a picture came, good or not.
	ready chan struct{} // Holds one when there is something to take.

	mu      sync.Mutex
	waiting []compressed
	gap     gap
	doubts  doubts // Those of the whole pictures that were dropped.
}

// gap is what the pictures to come cannot count on.
type gap struct {
	lost bool // One is missing since the last whole one.
	torn bool // One was missing before the last whole one.
}

// hides reports whether the next picture needs one that is missing.
func (g *gap) hides(p compressed) bool {
	if p.whole {
		g.torn, g.lost = g.lost, false
	}
	return g.lost || g.torn && p.leads
}

func newQueue(codec video.Codec) *queue {
	q := &queue{room: 30, gap: gap{lost: true}, came: make(chan struct{}, 1), ready: make(chan struct{}, 1)}
	if codec == video.JPEG {
		q.room = 1
	}
	return q
}

func signal(to chan struct{}) {
	select {
	case to <- struct{}{}:
	default:
	}
}

// add takes a picture as it came and returns how many are skipped, that one or others.
func (q *queue) add(p arrived, captured time.Time) (skipped int) {
	signal(q.came)
	if p.missing || p.data == nil || p.bad > 0 {
		q.broken()
	}
	if p.data == nil {
		return p.bad + 1
	}
	return p.bad + q.push(compressed{p, captured})
}

// push adds a picture and returns how many are skipped for it.
func (q *queue) push(p compressed) (skipped int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.gap.hides(p) {
		return 1
	}
	if len(q.waiting) >= q.room {
		skipped = len(q.waiting)
		for _, dropped := range q.waiting {
			skipped += q.doubts.add(dropped.doubts...)
		}
		clear(q.waiting) // The room goes on, and must not keep them.
		q.waiting = q.waiting[:0]
		if !p.whole {
			q.gap.lost = true
			return skipped + 1
		}
		q.gap.torn = true
	}
	if p.whole {
		skipped += q.doubts.add(p.doubts...)
		p.doubts, q.doubts = q.doubts, nil
	}
	q.waiting = append(q.waiting, p)
	signal(q.ready)
	return skipped
}

// broken says that a picture is missing after the ones that wait.
func (q *queue) broken() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.gap.lost = true
}

// spoiled says that the last picture taken could not be painted. Those that wait and need it
// are skipped, and it returns how many.
func (q *queue) spoiled() (skipped int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	waited, spoiled := len(q.waiting), gap{lost: true}
	q.waiting = slices.DeleteFunc(q.waiting, spoiled.hides)
	q.gap.lost, q.gap.torn = q.gap.lost || spoiled.lost, q.gap.torn || spoiled.torn
	return waited - len(q.waiting)
}

// left is how many pictures still wait.
func (q *queue) left() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.waiting)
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
