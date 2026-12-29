package client

import (
	"bytes"
	"cmp"
	"slices"
	"strings"

	"github.com/bluenviron/mediacommon/v2/pkg/bits"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
)

// syntax is how a codec tells its units apart. That of JPEG is empty.
type syntax struct {
	kind func(unit []byte) byte
	head int // The bytes before the unit's own.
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
	for _, unit := range units[1:] {
		if !s.is(unit, s.slice) && !s.sound(unit, s.after) {
			return false
		}
	}
	return s.begins(units[0])
}

// longest is more bytes than parameters have.
const longest = 4096

// known are the newest parameters that came, each kind before those that need it.
type known []parameters

// learn takes the parameters among some units that can be used. It returns the other units,
// and whether any of those was new.
func (k *known) learn(s syntax, units [][]byte) (rest [][]byte, news bool) {
	*k = slices.Clone(*k) // Others may have it.
	for _, unit := range units {
		if p, ok := k.read(s, unit); !ok {
			rest = append(rest, unit)
		} else if at := k.find(p.kind, p.id); at < 0 {
			*k, news = append(*k, p), true
		} else {
			news = news || !bytes.Equal((*k)[at].unit, unit)
			(*k)[at] = p
		}
	}
	slices.SortStableFunc(*k, func(a, b parameters) int { return cmp.Compare(a.kind, b.kind) })
	return rest, news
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

var syntax264 = syntax{
	kind: func(unit []byte) byte { return unit[0] & 31 }, head: 1,
	slice: [2]byte{1, 5}, whole: [2]byte{5, 5},
	parameters: map[byte]func([]byte) (parameters, bool){7: sequence264, 8: picture264},
	before:     checks{6: comments, 9: delimiter, 10: nothing, 11: nothing, 12: filling},
	after:      checks{6: comments, 10: nothing, 11: nothing, 12: filling},
}

var syntax265 = syntax{
	kind: func(unit []byte) byte { return unit[0] >> 1 & 63 }, head: 2,
	slice: [2]byte{0, 31}, whole: [2]byte{16, 21},
	parameters: map[byte]func([]byte) (parameters, bool){32: video265, 33: sequence265, 34: picture265},
	before:     checks{35 << 1: delimiter, 36 << 1: nothing, 37 << 1: nothing, 38 << 1: filling, 39 << 1: comments, 40 << 1: comments},
	after:      checks{36 << 1: nothing, 37 << 1: nothing, 38 << 1: filling, 39 << 1: comments, 40 << 1: comments},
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
	return parameters{id: uint32(p.ID)}, err == nil || strings.HasSuffix(err.Error(), "not supported yet")
}

func picture265(unit []byte) (parameters, bool) {
	var p h265.PPS
	err := p.Unmarshal(unit)
	return parameters{id: p.ID, of: p.SPSID, needs: 33}, err == nil && p.ID < 64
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
