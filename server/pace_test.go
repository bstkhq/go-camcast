package server

import (
	"testing"
	"time"
)

func TestPaceIsEvenAndKeepsTheRateOfASlowerChannel(t *testing.T) {
	// A camera's pictures come a little early or late, and its clock is not the computer's.
	jitters := map[string][]time.Duration{
		"steady":     {0},
		"to and fro": {0, time.Millisecond, 0, -time.Millisecond},
		"uneven":     {-4 * time.Millisecond, 3 * time.Millisecond, 0, 5 * time.Millisecond, -2 * time.Millisecond},
	}
	for _, real := range []float64{30, 29.97, 30.05} {
		for name, jitter := range jitters {
			for _, fps := range []int{30, 25, 20, 15, 10, 1} {
				p := newPace(fps, 30)
				start := time.Now()
				var sent []time.Duration
				for i := range 1800 {
					at := time.Duration(float64(i)*float64(time.Second)/real) + jitter[i%len(jitter)]
					if p.due(start.Add(at)) {
						sent = append(sent, at)
					}
				}
				if want := 60 * fps; len(sent) < want*98/100-1 || len(sent) > want*102/100+1 {
					t.Errorf("%s, %v to %d fps: %d pictures in a minute, want %d", name, real, fps, len(sent), want)
				}
				// With 30 to 20 or 25 some are one picture of the camera apart, and some two.
				const camera, slack = time.Second / 30, 10 * time.Millisecond
				least, most := camera*time.Duration(30/fps)-slack, camera*time.Duration((30+fps-1)/fps)+slack
				for i := range sent[1:] {
					if gap := sent[i+1] - sent[i]; gap < least || gap > most {
						t.Errorf("%s, %v to %d fps: %v between two, want from %v to %v", name, real, fps, gap, least, most)
						break
					}
				}
			}
		}
	}
}

func TestPaceGoesOnAfterAJump(t *testing.T) {
	for name, jump := range map[string]time.Duration{"the clock went back": -time.Hour, "it went forward": time.Hour, "the camera stopped": 3 * time.Second} {
		p, now := newPace(10, 30), time.Now()
		for i := range 30 {
			p.due(now.Add(time.Duration(i) * time.Second / 30))
		}
		now = now.Add(time.Second + jump)
		sent := 0
		for i := range 30 {
			if p.due(now.Add(time.Duration(i) * time.Second / 30)) {
				sent++
			}
		}
		if sent < 9 || sent > 11 {
			t.Errorf("%d pictures in the second after %s, want 10", sent, name)
		}
	}
}
