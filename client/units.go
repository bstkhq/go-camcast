package client

import (
	"bytes"
	"cmp"
	"slices"
	"strings"
	"sync"

	"github.com/bluenviron/mediacommon/v2/pkg/bits"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"
)

// syntax is how a codec tells its units apart. That of JPEG is empty.
type syntax struct {
	// kind is above all those there are for a unit that says it is damaged.
	kind func(unit []byte) byte
	head int  // The bytes before the unit's own.
	part byte // The kind of the packets with a part of a unit.
	// alike reports whether two slices can be of one picture.
	alike func(a, b []byte) bool
	// names gives the parameters that a slice of a whole picture names, by kind and id.
	names func(slice []byte) (kind byte, id uint32)
	// The first and the last kind of the parts of a picture, and of those that need no other.
	slice, whole [2]byte
	// parameters read each kind of them.
	parameters map[byte]func(unit []byte) (parameters, bool)
	// before and after check the rest of what may come before a picture and after its first
	// part, by its first byte.
	before, after checks
}

type checks map[byte]func(body []byte) bool

// parameters are what the decoder needs to read a picture. Those of a picture name those of
// the sequence they are for.
type parameters struct {
	kind   byte
	id, of uint32
	needs  byte // The kind of the ones it names, or none.
	unit   []byte
}

func (s syntax) is(unit []byte, kinds [2]byte) bool {
	return kinds[0] <= s.kind(unit) && s.kind(unit) <= kinds[1]
}

// begins reports whether a slice is the first one of its picture. Both codecs say it in the
// same bit, after the head.
func (s syntax) begins(unit []byte) bool {
	return len(unit) > s.head && unit[s.head]&0x80 != 0
}

// sound reports whether a unit is one of some, and what it says it is.
func (s syntax) sound(unit []byte, some checks) bool {
	check, ok := some[unit[0]]
	return ok && len(unit) >= s.head && check(bytes.TrimRight(unit[s.head:], "\x00"))
}

// intact reports whether nothing in a picture looks damaged, given its units from the first
// slice on.
func (s syntax) intact(units [][]byte) bool {
	last := units[0]
	for _, unit := range units[1:] {
		if !s.is(unit, s.slice) {
			if !s.sound(unit, s.after) {
				return false
			}
			continue
		}
		// The two fields of a picture may be of different kinds.
		if !s.begins(unit) && !s.alike(last, unit) {
			return false
		}
		last = unit
	}
	return s.begins(units[0])
}

// entire reports whether some packets have all the parts of each unit in them, and none says
// that it is damaged.
func (s syntax) entire(packets []*rtp.Packet) bool {
	open := false
	for _, p := range packets {
		if len(p.Payload) == 0 || p.Payload[0]&0x80 != 0 {
			return false
		}
		begins, ends := true, true
		if s.kind(p.Payload) == s.part && len(p.Payload) > s.head {
			begins, ends = p.Payload[s.head]&0x80 != 0, p.Payload[s.head]&0x40 != 0
		}
		if begins == open {
			return false
		}
		open = !ends
	}
	return !open
}

// longest is more bytes than parameters have.
const longest = 4096

// known are the newest parameters that came, each kind before those that need it.
type known []parameters

// learn takes the parameters among some units that can be used. It returns them, and the other
// units.
func (k *known) learn(s syntax, units [][]byte) (taken known, rest [][]byte) {
	*k = slices.Clone(*k) // Others may have it.
	for _, unit := range units {
		if p, ok := k.read(s, unit); ok {
			k.put(p)
			taken.put(p)
		} else {
			rest = append(rest, unit)
		}
	}
	return taken, rest
}

// put adds parameters, in the place of the ones that they replace.
func (k *known) put(p parameters) {
	if at := k.find(p.kind, p.id); at >= 0 {
		(*k)[at] = p
		return
	}
	*k = append(*k, p)
	slices.SortStableFunc(*k, func(a, b parameters) int { return cmp.Compare(a.kind, b.kind) })
}

// read reads parameters, which can be used if those that they need are known.
func (k *known) read(s syntax, unit []byte) (parameters, bool) {
	read, ok := s.parameters[s.kind(unit)]
	if !ok || len(unit) > longest {
		return parameters{}, false
	}
	p, ok := read(unit)
	p.kind, p.unit = s.kind(unit), unit
	return p, ok && (p.needs == 0 || k.find(p.needs, p.of) >= 0)
}

// chain gives the parameters of a kind and id, and those that they need.
func (k *known) chain(kind byte, id uint32) (out known) {
	for at := k.find(kind, id); at >= 0; at = k.find((*k)[at].needs, (*k)[at].of) {
		out.put((*k)[at])
	}
	return out
}

func (k *known) find(kind byte, id uint32) int {
	return slices.IndexFunc(*k, func(p parameters) bool { return p.kind == kind && p.id == id })
}

func (k *known) units() [][]byte {
	out := make([][]byte, 0, len(*k))
	for _, p := range *k {
		out = append(out, p.unit)
	}
	return out
}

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

func (p *proven) has(all known) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !slices.ContainsFunc(all, func(one parameters) bool {
		at := p.known.find(one.kind, one.id)
		return at < 0 || !bytes.Equal(p.known[at].unit, one.unit)
	})
}

var syntax264 = syntax{
	kind: func(unit []byte) byte { return unit[0] & 0x9f }, head: 1, part: 28,
	alike: alike264, names: names264,
	slice: [2]byte{1, 5}, whole: [2]byte{5, 5},
	parameters: map[byte]func([]byte) (parameters, bool){7: sequence264, 8: picture264},
	before:     checks{6: comments, 9: delimiter, 10: nothing, 11: nothing, 12: filling},
	after:      checks{6: comments, 10: nothing, 11: nothing, 12: filling},
}

var syntax265 = syntax{
	kind: func(unit []byte) byte { return unit[0] >> 1 }, head: 2, part: 49,
	alike: alike265, names: names265,
	slice: [2]byte{0, 31}, whole: [2]byte{16, 21},
	parameters: map[byte]func([]byte) (parameters, bool){32: video265, 33: sequence265, 34: picture265},
	before:     checks{35 << 1: delimiter, 36 << 1: nothing, 37 << 1: nothing, 38 << 1: filling, 39 << 1: comments, 40 << 1: comments},
	after:      checks{36 << 1: nothing, 37 << 1: nothing, 38 << 1: filling, 39 << 1: comments, 40 << 1: comments},
}

// alike264 compares the kind, and whether other pictures need it.
func alike264(a, b []byte) bool {
	return a[0]&31 == b[0]&31 && (a[0]&0x60 == 0) == (b[0]&0x60 == 0)
}

func alike265(a, b []byte) bool { return bytes.Equal(a[:min(2, len(a))], b[:min(2, len(b))]) }

// names264 reads what comes after the slice's place and its type.
func names264(slice []byte) (kind byte, id uint32) {
	body, at := h264.EmulationPreventionRemove(slice[1:min(len(slice), 32)]), 0
	for range 3 {
		var err error
		if id, err = bits.ReadGolombUnsigned(body, &at); err != nil {
			return 0, 0
		}
	}
	return 8, id
}

// names265 reads what comes after two bits: one of the first slice, and one of whole pictures.
func names265(slice []byte) (kind byte, id uint32) {
	at := 2
	id, err := bits.ReadGolombUnsigned(slice[2:min(len(slice), 32)], &at)
	if err != nil {
		return 0, 0
	}
	return 34, id
}

func sequence264(unit []byte) (parameters, bool) {
	var p h264.SPS
	err := p.Unmarshal(unit)
	return parameters{id: p.ID}, err == nil && p.ID < 32
}

func picture264(unit []byte) (parameters, bool) {
	body, at := h264.EmulationPreventionRemove(unit[1:]), 0
	id, bad := bits.ReadGolombUnsigned(body, &at)
	of, worse := bits.ReadGolombUnsigned(body, &at)
	return parameters{id: id, of: of, needs: 7}, bad == nil && worse == nil && id < 256
}

func video265(unit []byte) (parameters, bool) {
	// After its number and its layers come sixteen ones.
	if len(unit) < 6 || unit[4] != 0xff || unit[5] != 0xff {
		return parameters{}, false
	}
	return parameters{id: uint32(unit[2] >> 4)}, true
}

func sequence265(unit []byte) (parameters, bool) {
	var p h265.SPS
	err := p.Unmarshal(unit)
	// FFmpeg reads all that this reader does not.
	return parameters{id: uint32(p.ID), of: uint32(p.VPSID), needs: 32}, err == nil || strings.HasSuffix(err.Error(), "not supported yet")
}

func picture265(unit []byte) (parameters, bool) {
	var p h265.PPS
	err := p.Unmarshal(unit)
	// The shortest there may be has 31 bits. FFmpeg takes what is missing for zeros.
	return parameters{id: p.ID, of: p.SPSID, needs: 33}, err == nil && p.ID < 64 && len(unit) >= 6
}

// end is the last byte of a unit whose body fills whole ones.
const end = 0x80

func nothing(body []byte) bool { return len(body) == 0 }

func delimiter(body []byte) bool { return len(body) == 1 && body[0]&0x1f == 0x10 }

func filling(body []byte) bool {
	rest, ok := bytes.CutSuffix(body, []byte{end})
	return ok && len(bytes.TrimLeft(rest, "\xff")) == 0
}

// comments are one or more, each with its kind, its size and its own bytes.
func comments(body []byte) bool {
	body = h264.EmulationPreventionRemove(body)
	for left := len(body); left > 1; left = len(body) {
		_, body = number(body)
		size, rest := number(body)
		if size > len(rest) {
			return false
		}
		body = rest[size:]
	}
	return len(body) == 1 && body[0] == end
}

// number reads one that takes a byte more for each 255 in it.
func number(body []byte) (n int, rest []byte) {
	for len(body) > 0 {
		b := body[0]
		n, body = n+int(b), body[1:]
		if b != 0xff {
			break
		}
	}
	return n, body
}
