package client

import (
	"bytes"
	"slices"
	"sync"
)

// proven are the parameters that a whole picture was read with, and those of the description.
// Others that come on their own may be a damaged part of a picture.
type proven struct {
	mu    sync.Mutex
	known known
}

func (p *proven) add(worked known) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, one := range worked {
		p.known.put(one)
	}
}

// others gives the parameters that are not proven.
func (p *proven) others(all known) (out known) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, one := range all {
		if !p.known.has(one) {
			out = append(out, one)
		}
	}
	return out
}

// doubt is parameters that came on their own and are not proven, and how many times they did.
// If they are bad, each was a picture.
type doubt struct {
	parameters
	times int
}

type doubts []doubt

func (d doubts) total() (times int) {
	for _, one := range d {
		times += one.times
	}
	return times
}

// replace takes away those that others take the place of, and returns how many pictures they
// were: nothing was ever read with them.
func (d *doubts) replace(by known) (bad int) {
	*d = slices.DeleteFunc(*d, func(old doubt) bool {
		if by.find(old.kind, old.id) < 0 || by.has(old.parameters) {
			return false
		}
		bad += old.times
		return true
	})
	return bad
}

// add takes later ones, and returns how many pictures those that they replace were.
func (d *doubts) add(later ...doubt) (bad int) {
	for _, one := range later {
		bad += d.replace(known{one.parameters})
		at := slices.IndexFunc(*d, func(old doubt) bool { return old.kind == one.kind && old.id == one.id })
		if at < 0 {
			*d = append(*d, one)
		} else {
			(*d)[at].times += one.times
		}
	}
	return bad
}

// has reports whether these are among the known ones, byte by byte.
func (k *known) has(one parameters) bool {
	at := k.find(one.kind, one.id)
	return at >= 0 && bytes.Equal((*k)[at].unit, one.unit)
}
