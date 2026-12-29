package client

import (
	"errors"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtpmjpeg"
	"github.com/pion/rtp"

	"github.com/bstkhq/go-camcast/internal/video"
)

// track is how a channel's packets become pictures for the decoder.
type track struct {
	codec  video.Codec
	format format.Format
	// decode takes a packet and gives the units of a picture once it has them all, with the
	// timestamp of that picture, which may be the one before the packet's.
	decode func(*rtp.Packet) (units [][]byte, at uint32, err error)
	// whole reports whether the units need no other picture.
	whole func([][]byte) bool
	// parameters are what the decoder needs before the first picture, for the servers that
	// do not send them with it.
	parameters [][]byte

	last    uint32 // The timestamp of the last packet.
	gap     bool   // Packets were lost since then.
	damaged *uint32
	refused *uint32 // The picture that had a packet nobody could read.
}

// arrived is a picture that came whole, or what is left of it.
type arrived struct {
	data  []byte // As FFmpeg reads it.
	whole bool   // It needs no other picture, and lost nothing.
	at    uint32 // Its timestamp.
}

var errUnread = errors.New("a packet that cannot be read")

// lost says that packets are missing before the next one.
func (t *track) lost() { t.gap = true }

// unpack takes a packet and gives a picture once it has all its packets, or else nil. A
// picture that lost a packet in its middle or at its end is not whole, and one that lost its
// start never looks so. The error comes once for each picture that cannot be read, and what
// follows of it is left out.
func (t *track) unpack(p *rtp.Packet) (*arrived, error) {
	if t.gap {
		last := t.last
		t.gap, t.damaged = false, &last
	}
	t.last = p.Timestamp
	units, at, err := t.decode(p)
	if err != nil && !unfinished(err) && !is(t.refused, p.Timestamp) {
		t.refused = &p.Timestamp
		return nil, errUnread
	}
	if err != nil || is(t.refused, at) {
		return nil, nil
	}
	whole := t.whole(units)
	return &arrived{t.join(units, whole), whole && !is(t.damaged, at), at}, nil
}

func is(noted *uint32, timestamp uint32) bool { return noted != nil && *noted == timestamp }

// unfinished reports whether nothing is wrong with a packet: its picture has more to come, or
// had its start before the client came or in a packet that was lost.
func unfinished(err error) bool {
	for _, usual := range []error{
		rtpmjpeg.ErrMorePacketsNeeded, rtpmjpeg.ErrNonStartingPacketAndNoPrevious,
		rtph264.ErrMorePacketsNeeded, rtph264.ErrNonStartingPacketAndNoPrevious,
		rtph265.ErrMorePacketsNeeded, rtph265.ErrNonStartingPacketAndNoPrevious,
	} {
		if errors.Is(err, usual) {
			return true
		}
	}
	return false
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
	decoder, err := f.CreateDecoder()
	if err != nil {
		return nil, err
	}
	return &track{codec: video.JPEG, format: f, whole: func([][]byte) bool { return true },
		decode: func(p *rtp.Packet) ([][]byte, uint32, error) {
			jpeg, err := decoder.Decode(p)
			return [][]byte{jpeg}, p.Timestamp, err
		}}, nil
}

func h264Track(f *format.H264) (*track, error) {
	decoder, err := f.CreateDecoder()
	if err != nil {
		return nil, err
	}
	return &track{codec: video.H264, format: f, decode: decoder.Decode2, parameters: present(f.SPS, f.PPS),
		whole: has(func(unit []byte) bool { return unit[0]&31 == 5 && first(unit, 1) })}, nil
}

func h265Track(f *format.H265) (*track, error) {
	decoder, err := f.CreateDecoder()
	if err != nil {
		return nil, err
	}
	return &track{codec: video.H265, format: f, decode: decoder.Decode2, parameters: present(f.VPS, f.SPS, f.PPS),
		whole: has(func(unit []byte) bool {
			kind := unit[0] >> 1 & 63
			return 16 <= kind && kind <= 21 && first(unit, 2)
		})}, nil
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

func has(match func(unit []byte) bool) func([][]byte) bool {
	return func(units [][]byte) bool {
		for _, unit := range units {
			if len(unit) > 0 && match(unit) {
				return true
			}
		}
		return false
	}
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
