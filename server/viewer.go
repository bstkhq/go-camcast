package server

import (
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
)

const (
	// late is how old a picture is, as it is sent, that a player should not begin with. One that
	// gets it and the next ones on time, as VLC, keeps the difference as delay for as long as it
	// watches.
	late = 150 * time.Millisecond
	// settling is the least of that time that is left for viewers to get ready.
	settling = 50 * time.Millisecond
	// patience is how long a viewer waits for one that is not. On a computer where all of
	// them are late, it begins with that.
	patience = time.Second
	// overdue is how long before the encoder starts again, to have a whole one at once. A new
	// one has as long, so it happens once at most for each viewer.
	overdue = 1500 * time.Millisecond
	// longest is how long a viewer waits in all, less than the time that players give a server
	// to answer.
	longest = 2500 * time.Millisecond
	// seating is how long the others wait for one that begins with an old picture. One that
	// takes longer, or longer than a new one has, would begin in the middle, so it is told to
	// come back.
	seating = 200 * time.Millisecond
)

// viewer is someone who watches. On a compressed channel it gets nothing until there is a
// picture that it can begin with.
type viewer struct {
	address, user string
	protocol      gortsplib.Protocol
	since         time.Time

	begun  bool
	turn   chan struct{} // Closed when the next picture is one that it can begin with.
	seated chan struct{} // Closed once it gets what the channel sends.
	fate   atomic.Bool   // Set by the first of sit and miss.
	expel  func()        // Ends its session.
}

func newViewer(address, user string, protocol gortsplib.Protocol, expel func()) *viewer {
	return &viewer{address: address, user: user, protocol: protocol, since: time.Now(), turn: make(chan struct{}), seated: make(chan struct{}), expel: expel}
}

// sit says that the viewer is ready, and reports whether it is in time.
func (v *viewer) sit() bool {
	if !v.fate.CompareAndSwap(false, true) {
		return false
	}
	close(v.seated)
	return true
}

// miss gives the viewer's place up, unless it sat.
func (v *viewer) miss() {
	if v.fate.CompareAndSwap(false, true) {
		v.expel()
	}
}

// wait waits for the viewer's turn, and reports whether it came.
func (v *viewer) wait(stop <-chan struct{}) bool {
	limit := time.NewTimer(longest)
	defer limit.Stop()
	select {
	case <-v.turn:
		return true
	case <-limit.C:
	case <-stop:
	}
	return false
}

// admit gives their turn to the viewers that can begin with the next picture, which is a whole
// one of some age, and waits until they are ready for it.
func (c *channel) admit(age time.Duration) {
	left := seating
	if fresh(age) {
		left = late - age
	}
	limit := time.NewTimer(left)
	defer limit.Stop()
	for _, v := range c.beginners(age) {
		select {
		case <-v.seated:
		case <-limit.C:
			limit.Reset(0) // The rest have no more time.
			v.miss()
		}
	}
}

// fresh reports whether a picture of some age can be sent before it is late.
func fresh(age time.Duration) bool { return age <= late-settling }

func (c *channel) beginners(age time.Duration) []*viewer {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*viewer
	for _, v := range c.viewers {
		if !v.begun && (fresh(age) || time.Since(v.since) >= patience) {
			v.begun = true
			close(v.turn)
			out = append(out, v)
		}
	}
	return out
}

// finished reports whether nobody watches, or someone has waited so long for a whole picture
// of an encoder that it is better to start again. It is given when that one began.
func (c *channel) finished(began time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.viewers {
		if !v.begun && min(time.Since(v.since), time.Since(began)) > overdue {
			return true
		}
	}
	return len(c.viewers) == 0
}
