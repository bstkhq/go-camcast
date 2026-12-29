package server

import "time"

// pace chooses the pictures of a channel slower than its camera, the nearest ones to a clock
// of its own rate. With no time between them, all are due.
type pace struct {
	every time.Duration
	early time.Duration // Half the time between the camera's: the next one would be further.
	next  time.Time
}

func newPace(channel, camera int) pace {
	if channel == 0 || channel == camera {
		return pace{}
	}
	return pace{every: time.Second / time.Duration(channel), early: time.Second / time.Duration(2*camera)}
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
	// It follows the camera's clock little by little, as no two run the same.
	p.next = at.Add(ahead - ahead/8 + p.every)
	return true
}
