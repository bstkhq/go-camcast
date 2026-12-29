package server

import (
	"time"

	"github.com/bluenviron/gortsplib/v5"
)

const (
	// late is how old a picture is that a player should not begin with. One that gets it and
	// the next ones on time, as VLC, keeps the difference as delay for as long as it watches.
	late = 150 * time.Millisecond
	// patience is how long a viewer waits for one that is not. On a computer where all of
	// them are late, it begins with that.
	patience = time.Second
	// overdue is how long before the encoder starts again, to have a whole one at once.
	overdue = 1500 * time.Millisecond
	// longest is how long a viewer waits in all, less than the time that players give a server
	// to answer.
	longest = 2500 * time.Millisecond
	// seating is how long the others wait for one that begins, at most.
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
}

func newViewer(address, user string, protocol gortsplib.Protocol) *viewer {
	return &viewer{address: address, user: user, protocol: protocol, since: time.Now(), turn: make(chan struct{}), seated: make(chan struct{})}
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
	limit := time.NewTimer(seating)
	defer limit.Stop()
	for _, v := range c.beginners(age) {
		select {
		case <-v.seated:
		case <-limit.C:
			return
		}
	}
}

func (c *channel) beginners(age time.Duration) []*viewer {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*viewer
	for _, v := range c.viewers {
		if !v.begun && (age <= late || time.Since(v.since) > patience) {
			v.begun = true
			close(v.turn)
			out = append(out, v)
		}
	}
	return out
}

// finished reports whether nobody watches, or someone waited so long for a whole picture that
// it is better to start again.
func (c *channel) finished() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.viewers {
		if !v.begun && time.Since(v.since) > overdue {
			return true
		}
	}
	return len(c.viewers) == 0
}
