package client

import (
	"cmp"
	"errors"
	"slices"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtpmjpeg"
	"github.com/pion/rtp"

	"github.com/bstkhq/go-camcast/internal/video"
)

// largest is more bytes than a picture has, with all that goes with it.
const largest = 16 << 20

// track is how a channel's packets become pictures for the decoder. It gathers the packets of
// each picture before it reads them, so that nothing of one is ever taken for another's.
type track struct {
	codec  video.Codec
	format format.Format
	// unpacker returns what gives the units of one picture. It is new for each.
	unpacker func() (unpack, error)
	syntax   syntax
	// parameters are what the decoder needs before a picture, for the servers that do not
	// send them with each whole one. They are the newest ones that came.
	parameters [][]byte

	open    gathered
	missing bool     // Packets were lost since the last picture ended.
	loose   [][]byte // Units that came without a picture and go with the next one.
}

// syntax is how a codec tells its units apart. That of JPEG is empty.
type syntax struct {
	kind func(unit []byte) byte
	head int // The bytes before the unit's own.
	// The first and the last kind of each: a part of a picture, a part of one that needs no
	// other, and parameters.
	slice, whole, parameters [2]byte
	// others are the first bytes of the units that may come between two pictures, with the
	// size of the unit, or 0 for any.
	others map[byte]int
}

func (s syntax) is(unit []byte, kinds [2]byte) bool {
	return kinds[0] <= s.kind(unit) && s.kind(unit) <= kinds[1]
}

// begins reports whether a unit begins a picture that needs no other. Both codecs say in the
// same bit, after the head, whether a slice is the first one of its picture.
func (s syntax) begins(unit []byte) bool {
	return s.is(unit, s.whole) && len(unit) > s.head && unit[s.head]&0x80 != 0
}

// between reports whether a unit may come without a picture. One that may not is a damaged
// part of a picture.
func (s syntax) between(unit []byte) bool {
	size, ok := s.others[unit[0]]
	return s.is(unit, s.parameters) || ok && (size == 0 || size == len(unit))
}

// unpack takes a packet, and gives the units of a picture with its last one.
type unpack func(*rtp.Packet) ([][]byte, error)

// gathered is the packets of a picture that came so far. All have its timestamp.
type gathered struct {
	packets []*rtp.Packet
	size    int
	damaged bool // Some were lost.
}

// arrived is a picture that ended.
type arrived struct {
	data    []byte // As FFmpeg reads it, or nil if it is broken.
	whole   bool   // It needs no other picture.
	missing bool   // Something was lost before it.
	at      uint32 // Its timestamp.
}

// lost says that packets are missing before the next one.
func (t *track) lost() {
	if len(t.open.packets) > 0 {
		t.open.damaged = true
	} else {
		t.missing = true
	}
}

// add takes a packet and gives the pictures that end with it, in order: the one before it, if
// no packet was marked as its last, and its own.
func (t *track) add(p *rtp.Packet) []arrived {
	var out []arrived
	if len(t.open.packets) > 0 && t.open.packets[0].Timestamp != p.Timestamp {
		out = t.end(out)
	}
	if t.open.size += len(p.Payload); t.open.size+size(t.loose) > largest {
		t.open.damaged, t.open.packets = true, nil
	}
	t.open.packets = append(t.open.packets, p)
	if p.Marker {
		out = t.end(out)
	}
	return out
}

// end adds the open picture to the others. What may come without one waits for the next.
func (t *track) end(out []arrived) []arrived {
	open, loose, missing := t.open, t.loose, t.missing
	t.open, t.loose, t.missing = gathered{}, nil, false
	picture := arrived{missing: missing, at: open.packets[0].Timestamp}
	units, err := t.read(open)
	if err != nil {
		return append(out, picture)
	}
	if t.codec == video.JPEG {
		picture.whole, picture.data = true, units[0]
		return append(out, picture)
	}
	t.learn(units)
	units = append(loose, units...)
	if !slices.ContainsFunc(units, func(unit []byte) bool { return t.syntax.is(unit, t.syntax.slice) }) {
		if slices.ContainsFunc(units, func(unit []byte) bool { return !t.syntax.between(unit) }) {
			return append(out, picture)
		}
		t.loose, t.missing = units, missing
		return out
	}
	if picture.whole = slices.ContainsFunc(units, t.syntax.begins); picture.whole {
		units = append(slices.Clone(t.parameters), units...)
	}
	picture.data = join(units)
	return append(out, picture)
}

// learn keeps the parameters that came, instead of those before of the same kinds.
func (t *track) learn(units [][]byte) {
	came := map[byte]bool{}
	var fresh [][]byte
	for _, unit := range units {
		if t.syntax.is(unit, t.syntax.parameters) {
			came[t.syntax.kind(unit)] = true
			fresh = append(fresh, unit)
		}
	}
	for _, unit := range t.parameters {
		if !came[t.syntax.kind(unit)] {
			fresh = append(fresh, unit)
		}
	}
	// Each kind needs the one before it.
	slices.SortStableFunc(fresh, func(a, b []byte) int { return cmp.Compare(t.syntax.kind(a), t.syntax.kind(b)) })
	t.parameters = fresh
}

var errDamaged = errors.New("packets were lost")

// read gives the units of a picture.
func (t *track) read(g gathered) ([][]byte, error) {
	if g.damaged {
		return nil, errDamaged
	}
	unpack, err := t.unpacker()
	if err != nil {
		return nil, err
	}
	for i, p := range g.packets {
		// Its last packet may have no mark.
		p := &rtp.Packet{Header: p.Header, Payload: p.Payload}
		p.Marker = i == len(g.packets)-1
		units, err := unpack(p)
		if err == nil {
			return units, nil
		}
		if p.Marker || !more(err) {
			return nil, err
		}
	}
	return nil, errDamaged
}

func more(err error) bool {
	return errors.Is(err, rtpmjpeg.ErrMorePacketsNeeded) || errors.Is(err, rtph264.ErrMorePacketsNeeded) || errors.Is(err, rtph265.ErrMorePacketsNeeded)
}

func findTrack(session *description.Session) (*description.Media, *track, error) {
	var h264 *format.H264
	if media := session.FindFormat(&h264); media != nil {
		t, err := h264Track(h264)
		return media, t, err
	}
	var h265 *format.H265
	if media := session.FindFormat(&h265); media != nil {
		t, err := h265Track(h265)
		return media, t, err
	}
	var jpeg *format.MJPEG
	if media := session.FindFormat(&jpeg); media != nil {
		t, err := jpegTrack(jpeg)
		return media, t, err
	}
	return nil, nil, errors.New("the channel has no video in jpeg, h264 or h265")
}

func jpegTrack(f *format.MJPEG) (*track, error) {
	return &track{codec: video.JPEG, format: f, unpacker: func() (unpack, error) {
		decoder, err := f.CreateDecoder()
		if err != nil {
			return nil, err
		}
		return func(p *rtp.Packet) ([][]byte, error) {
			jpeg, err := decoder.Decode(p)
			return [][]byte{jpeg}, err
		}, nil
	}}, nil
}

var syntax264 = syntax{
	kind: func(unit []byte) byte { return unit[0] & 31 }, head: 1,
	slice: [2]byte{1, 5}, whole: [2]byte{5, 5}, parameters: [2]byte{7, 8},
	// A comment, a delimiter, the end of a sequence and of a stream, and filling.
	others: map[byte]int{6: 0, 9: 2, 10: 1, 11: 1, 12: 0},
}

var syntax265 = syntax{
	kind: func(unit []byte) byte { return unit[0] >> 1 & 63 }, head: 2,
	slice: [2]byte{0, 31}, whole: [2]byte{16, 21}, parameters: [2]byte{32, 34},
	// A delimiter, the end of a sequence and of a stream, filling and comments.
	others: map[byte]int{35 << 1: 3, 36 << 1: 2, 37 << 1: 2, 38 << 1: 0, 39 << 1: 0, 40 << 1: 0},
}

func h264Track(f *format.H264) (*track, error) {
	t := &track{codec: video.H264, format: f, syntax: syntax264, parameters: present(f.SPS, f.PPS), unpacker: func() (unpack, error) {
		decoder, err := f.CreateDecoder()
		if err != nil {
			return nil, err
		}
		return units(decoder.Decode2), nil
	}}
	_, err := t.unpacker()
	return t, err
}

func h265Track(f *format.H265) (*track, error) {
	t := &track{codec: video.H265, format: f, syntax: syntax265, parameters: present(f.VPS, f.SPS, f.PPS), unpacker: func() (unpack, error) {
		decoder, err := f.CreateDecoder()
		if err != nil {
			return nil, err
		}
		return units(decoder.Decode2), nil
	}}
	_, err := t.unpacker()
	return t, err
}

// units leaves out the timestamp, which is that of all the packets.
func units(decode func(*rtp.Packet) ([][]byte, uint32, error)) unpack {
	return func(p *rtp.Packet) ([][]byte, error) {
		units, _, err := decode(p)
		return units, err
	}
}

func present(units ...[]byte) [][]byte {
	var out [][]byte
	for _, unit := range units {
		if len(unit) > 0 {
			out = append(out, unit)
		}
	}
	return out
}

// mark is what FFmpeg reads before each unit.
var mark = []byte{0, 0, 0, 1}

// size is that of the units joined.
func size(units [][]byte) (bytes int) {
	for _, unit := range units {
		bytes += len(mark) + len(unit)
	}
	return bytes
}

// join puts the units together as FFmpeg reads them, or gives nil if they are too large.
func join(units [][]byte) []byte {
	if size(units) > largest {
		return nil
	}
	out := make([]byte, 0, size(units))
	for _, unit := range units {
		out = append(append(out, mark...), unit...)
	}
	return out
}
