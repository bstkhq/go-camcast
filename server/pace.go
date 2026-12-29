package server

import "time"

// pace chooses the pictures of a channel slower than its camera, the nearest ones to a clock
// of its own rate. With no time between them, all are due.
type pace struct {
	every time.Duration
	early time.Duration // Half the time between the camera's: the next one would be further.
	next  time.Time
	// follow is whether the clock goes little by little with the camera's, as no two run the
	// same. It is for a channel that has one in some of its pictures, always as many: when
	// the clocks come apart it would have one too soon and the next too late. Any other rate
	// has such pictures anyway, and following would turn it into the camera's.
	follow bool
}

func newPace(channel, camera int) pace {
	if channel == 0 || channel == camera {
		return pace{}
	}
	return pace{every: time.Second / time.Duration(channel), early: time.Second / time.Duration(2*camera), follow: camera%channel == 0}
}

func (p *pace) due(at time.Time) bool {
	// Further ahead than that, it is the computer's clock that went back.
	ahead := p.next.Sub(at)
	if p.early < ahead && ahead <= p.every+p.early {
		return false
	}
	if ahead < -p.every || ahead > p.every {
		ahead = 0 // It begins, or begins again.
	}
	if p.follow {
		ahead -= ahead / 8
	}
	p.next = at.Add(ahead + p.every)
	return true
}
