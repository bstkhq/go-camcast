package main

import (
	"fmt"
	"slices"
	"time"

	"github.com/bstkhq/go-camcast/client"
)

// summary is what was seen of a channel.
type summary struct {
	last    client.Picture
	gap     time.Duration // The longest between two pictures.
	delays  []time.Duration
	told    int   // How many delays the seconds before had.
	begun   bool  // Pictures came in a second before this one.
	seconds []int // The pictures of each one since then.
	now     int   // Those of this one.
	stats   client.Stats
}

// add takes the newest picture, which may be the last one again.
func (s *summary) add(p client.Picture) {
	if p.Number == s.last.Number {
		return
	}
	if s.last.Number > 0 {
		s.gap = max(s.gap, p.Ready.Sub(s.last.Ready))
	}
	if !p.Captured.IsZero() {
		s.delays = append(s.delays, p.Ready.Sub(p.Captured))
	}
	s.last = p
	s.now++
}

// second ends one, and says how it was.
func (s *summary) second() string {
	line := fmt.Sprintf("%d pictures%s", s.now, spread(s.delays[s.told:]))
	if s.begun {
		s.seconds = append(s.seconds, s.now)
	}
	s.begun, s.now, s.told = s.last.Number > 0, 0, len(s.delays)
	return line
}

// total says how it all was.
func (s *summary) total() string {
	text := fmt.Sprintf("longest gap %v%s\n", s.gap.Round(time.Millisecond), spread(s.delays))
	if len(s.seconds) > 0 {
		text += fmt.Sprintf("worst second %d pictures\n", slices.Min(s.seconds))
	}
	return text
}

// spread says how long pictures took from captured to ready.
func spread(delays []time.Duration) string {
	if len(delays) == 0 {
		return ""
	}
	sorted := slices.Sorted(slices.Values(delays))
	at := func(percent int) time.Duration {
		return sorted[(len(sorted)-1)*percent/100].Round(100 * time.Microsecond)
	}
	return fmt.Sprintf(", delay %v median, %v at 95%%, %v worst", at(50), at(95), at(100))
}
