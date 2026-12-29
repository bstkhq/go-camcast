package server

import (
	"testing"
	"time"
)

const cameraEvery = time.Second / 30

// outcome is a picture that was sent, and how old it was by then.
type outcome struct {
	number int
	delay  time.Duration
}

// simulate runs a channel for n pictures of a camera on a clock of its own. Picture i takes
// takes(i) to compress and send.
func simulate(n int, takes func(i int) time.Duration) []outcome {
	b := backlog{every: cameraEvery}
	frames := make(chan Frame, waiting)
	start := time.Unix(0, 0)
	captured := func(i int) time.Time { return start.Add(time.Duration(i) * cameraEvery) }
	var out []outcome
	now, came := start, 0
	arrive := func() {
		for ; came < n && !captured(came).After(now); came++ {
			push(frames, Frame{Captured: captured(came), FPS: came})
		}
	}
	for arrive(); came < n || len(frames) > 0; arrive() {
		if len(frames) == 0 {
			now = captured(came)
			continue
		}
		f := b.next(<-frames, frames)
		took := takes(f.FPS)
		now = now.Add(took)
		b.sent(took)
		out = append(out, outcome{f.FPS, now.Sub(f.Captured)})
	}
	return out
}

func TestAfterAStopEveryPictureGoesAndTheDelayComesBack(t *testing.T) {
	const stop = 150 * time.Millisecond
	for _, c := range []struct {
		usual time.Duration
		back  int // How many pictures it needs to catch up.
	}{{14 * time.Millisecond, 10}, {26 * time.Millisecond, 20}, {29 * time.Millisecond, 30}} {
		out := simulate(300, func(i int) time.Duration {
			if i%100 == 50 {
				return stop
			}
			return c.usual
		})
		if len(out) != 300 {
			t.Errorf("at %v a picture it sent %d of 300", c.usual, len(out))
		}
		for _, o := range out {
			if since := o.number % 100; (since < 50 || since > 50+c.back) && o.delay != c.usual {
				t.Errorf("at %v a picture, number %d is %v old, want as before the stop", c.usual, o.number, o.delay)
			}
		}
	}
}

func TestALongStopSkipsToTheNewest(t *testing.T) {
	const usual = 14 * time.Millisecond
	out := simulate(200, func(i int) time.Duration {
		if i == 50 {
			return time.Second
		}
		return usual
	})
	for _, o := range out {
		if o.number > 50 && o.delay > usual+cameraEvery {
			t.Errorf("picture %d is %v old after a long stop", o.number, o.delay)
		}
	}
}

func TestASlowComputerSkipsPicturesAndAddsNoDelay(t *testing.T) {
	for _, takes := range []time.Duration{34, 40, 50, 80, 200} {
		takes *= time.Millisecond
		out := simulate(600, func(int) time.Duration { return takes })
		// The last one has no newer one after it.
		for _, o := range out[remembered : len(out)-1] {
			if o.delay > takes+cameraEvery {
				t.Errorf("at %v a picture, number %d is %v old", takes, o.number, o.delay)
				break
			}
		}
		if want := int(600 * cameraEvery / takes); len(out) < want*9/10 {
			t.Errorf("at %v a picture it sent %d, and had time for %d", takes, len(out), want)
		}
	}
}

func TestAComputerThatIsSlowOnlyAtTimesAddsNoDelayEither(t *testing.T) {
	// Each needs more time than there is, though most of its pictures do not.
	for _, c := range []struct {
		every       int
		long, usual time.Duration
	}{{3, 65, 25}, {5, 100, 20}, {10, 220, 15}} {
		out := simulate(600, func(i int) time.Duration {
			if i%c.every == 0 {
				return c.long * time.Millisecond
			}
			return c.usual * time.Millisecond
		})
		late := 0
		for _, o := range out[2*remembered : len(out)-1] {
			took := c.usual
			if o.number%c.every == 0 {
				took = c.long
			}
			if o.delay-took*time.Millisecond > cameraEvery {
				late++
			}
		}
		if late > 0 {
			t.Errorf("%v every %d and %v: %d of %d waited over a picture's time", c.long, c.every, c.usual, late, len(out))
		}
	}
}

func TestAComputerThatIsJustInTimeDoesNotStayBehind(t *testing.T) {
	// It has time for each picture, but almost none left to catch up with.
	const usual = 32 * time.Millisecond
	out := simulate(600, func(i int) time.Duration {
		if i == 50 {
			return 150 * time.Millisecond
		}
		return usual
	})
	for _, o := range out {
		if o.number > 70 && o.delay > usual+cameraEvery {
			t.Fatalf("picture %d is still %v old", o.number, o.delay)
		}
	}
}

func TestAShortSlowSpellLosesNoPicture(t *testing.T) {
	const usual, slow = 20 * time.Millisecond, 50 * time.Millisecond
	out := simulate(300, func(i int) time.Duration {
		if i >= 100 && i < 108 {
			return slow
		}
		return usual
	})
	if len(out) != 300 {
		t.Errorf("sent %d pictures of 300", len(out))
	}
	for _, o := range out {
		if o.number > 130 && o.delay != usual {
			t.Errorf("picture %d is %v old, long after the spell", o.number, o.delay)
		}
	}
}
