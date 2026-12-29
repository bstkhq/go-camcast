package client

import (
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

// largest is more bytes than a picture has.
const largest = 16 << 20

// track is how a channel's packets become pictures for the decoder. It gathers the packets of
// each picture before it reads them, so that nothing of one is ever taken for another's.
type track struct {
	codec  video.Codec
	format format.Format
	// unpacker returns what gives the units of one picture. It is new for each.
	unpacker func() (unpack, error)
	// whole reports whether a unit begins a picture that needs no other.
	whole func(unit []byte) bool
	// slice reports whether a unit has a part of a picture, and not only what comes with it.
	slice func(unit []byte) bool
	// parameters are what the decoder needs before the first picture, for the servers that
	// do not send them with it.
	parameters [][]byte

	open    gathered
	missing bool     // Packets were lost since the last picture ended.
	loose   [][]byte // Units that came without a picture and go with the next one.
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
	if t.open.size += len(p.Payload); t.open.size > largest {
		t.open.damaged, t.open.packets = true, nil
	}
	t.open.packets = append(t.open.packets, p)
	if p.Marker {
		out = t.end(out)
	}
	return out
}

// end adds the open picture to the others. What has no part of a picture waits for the next.
func (t *track) end(out []arrived) []arrived {
	open, missing := t.open, t.missing
	t.open, t.missing = gathered{}, false
	picture := arrived{missing: missing, at: open.packets[0].Timestamp}
	units, err := t.read(open)
	if err != nil {
		t.loose = nil
		return append(out, picture)
	}
	units = append(t.loose, units...)
	if !slices.ContainsFunc(units, t.slice) && len(units) < 64 {
		t.loose, t.missing = units, missing
		return out
	}
	t.loose = nil
	picture.whole = slices.ContainsFunc(units, t.whole)
	picture.data = t.join(units, picture.whole)
	return append(out, picture)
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
	all := func([]byte) bool { return true }
	return &track{codec: video.JPEG, format: f, whole: all, slice: all, unpacker: func() (unpack, error) {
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

func h264Track(f *format.H264) (*track, error) {
	t := &track{codec: video.H264, format: f, parameters: present(f.SPS, f.PPS), unpacker: func() (unpack, error) {
		decoder, err := f.CreateDecoder()
		if err != nil {
			return nil, err
		}
		return units(decoder.Decode2), nil
	}}
	t.whole = func(unit []byte) bool { return unit[0]&31 == 5 && first(unit, 1) }
	t.slice = func(unit []byte) bool { return 1 <= unit[0]&31 && unit[0]&31 <= 5 }
	_, err := t.unpacker()
	return t, err
}

func h265Track(f *format.H265) (*track, error) {
	t := &track{codec: video.H265, format: f, parameters: present(f.VPS, f.SPS, f.PPS), unpacker: func() (unpack, error) {
		decoder, err := f.CreateDecoder()
		if err != nil {
			return nil, err
		}
		return units(decoder.Decode2), nil
	}}
	t.whole = func(unit []byte) bool {
		kind := unit[0] >> 1 & 63
		return 16 <= kind && kind <= 21 && first(unit, 2)
	}
	t.slice = func(unit []byte) bool { return unit[0]>>1&63 < 32 }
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

// first reports whether a slice, after a head of so many bytes, is the first of its picture.
// Both codecs say it in the same bit.
func first(unit []byte, head int) bool { return len(unit) > head && unit[head]&0x80 != 0 }

func present(units ...[]byte) [][]byte {
	var out [][]byte
	for _, unit := range units {
		if len(unit) > 0 {
			out = append(out, unit)
		}
	}
	return out
}

// join puts the units together as FFmpeg reads them.
func (t *track) join(units [][]byte, whole bool) []byte {
	if t.codec == video.JPEG {
		return units[0]
	}
	if whole {
		units = append(append([][]byte{}, t.parameters...), units...)
	}
	size := 0
	for _, unit := range units {
		size += 4 + len(unit)
	}
	out := make([]byte, 0, size)
	for _, unit := range units {
		out = append(append(out, 0, 0, 0, 1), unit...)
	}
	return out
}
