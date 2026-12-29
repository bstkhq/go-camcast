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
	// parameters go before each whole picture, for the servers that do not send them with it.
	parameters known
	proven     proven

	open    gathered
	missing bool // Packets were lost since the last picture ended.
	between between
}

// between is what came without a picture since the last one, and goes with the next.
type between struct {
	units [][]byte
	// parameters are all those known by then. They are for a whole picture. If the next one
	// is not, they were a damaged part of another.
	parameters known
	doubts     doubts
}

// unpack takes a packet, and gives the units of a picture with its last one.
type unpack func(*rtp.Packet) ([][]byte, error)

// gathered is the packets of a picture that came so far. All have its timestamp.
type gathered struct {
	packets []*rtp.Packet
	size    int
	turn    turn // The client's as the first one came.
	damaged bool // Some were lost.
}

// arrived is a picture that ended.
type arrived struct {
	data []byte // As FFmpeg reads it, or nil if it is broken.
	// parameters are what to read it with: the newest for a whole picture, or those that came
	// with one that is not.
	parameters known
	whole      bool   // It needs no other picture.
	leads      bool   // It may need others from before the last whole one.
	names      known  // The parameters that a whole one says it needs.
	doubts     doubts // For the reader of a whole one to tell.
	bad        int    // The pictures before it that were taken for parameters.
	missing    bool   // Something was lost before it.
	at         uint32 // Its timestamp.
	turn       turn   // The client's as it began to come.
}

// lost says that packets are missing before the next one.
func (t *track) lost() {
	if len(t.open.packets) > 0 {
		t.open.damaged = true
	} else {
		t.missing = true
	}
}

// add takes a packet, with the client's turn as it came, and gives the pictures that end with
// it, in order: the one before it, if no packet was marked as its last, and its own.
func (t *track) add(p *rtp.Packet, now turn) []arrived {
	var out []arrived
	if len(t.open.packets) > 0 && t.open.packets[0].Timestamp != p.Timestamp {
		out = t.end(out)
	}
	if len(t.open.packets) == 0 {
		t.open.turn = now
	}
	if t.open.size += len(p.Payload); t.open.size+size(t.between.units) > largest {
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
	open, before, missing := t.open, t.between, t.missing
	t.open, t.between, t.missing = gathered{}, between{parameters: t.parameters}, false
	picture := arrived{missing: missing, at: open.packets[0].Timestamp, turn: open.turn}
	units, err := t.read(open)
	if err != nil {
		return t.broken(out, picture, before)
	}
	if t.codec == video.JPEG {
		picture.whole, picture.data = true, units[0]
		return append(out, picture)
	}
	return t.sort(out, picture, before, units)
}

// left is how many pictures came in part, once no more packets come.
func (t *track) left() int { return min(len(t.open.packets), 1) }

// broken adds a picture that cannot be read. The parameters before it are still for the next
// whole one.
func (t *track) broken(out []arrived, picture arrived, before between) []arrived {
	t.between = between{parameters: before.parameters, doubts: before.doubts}
	return append(out, picture)
}

// sort finds what the units of a picture are, and fills it with them and those that came
// before.
func (t *track) sort(out []arrived, picture arrived, before between, units [][]byte) []arrived {
	first := slices.IndexFunc(units, func(unit []byte) bool { return t.syntax.is(unit, t.syntax.slice) })
	if first < 0 {
		return t.wait(out, picture, before, units)
	}
	if !t.syntax.intact(units[first:]) {
		return t.broken(out, picture, before)
	}
	picture.whole, picture.leads = t.syntax.is(units[first], t.syntax.whole), t.syntax.is(units[first], t.syntax.leads)
	if !picture.whole && len(before.doubts) > 0 {
		picture.bad, before = before.doubts.total(), between{parameters: t.parameters}
	}
	taken, rest := before.parameters.learn(t.syntax, units)
	picture.bad += before.doubts.replace(taken)
	picture.doubts = before.doubts
	t.parameters = before.parameters
	t.between.parameters = t.parameters
	picture.data = join(append(before.units, rest...))
	if picture.whole {
		taken = t.parameters
		picture.names = t.parameters.chain(t.syntax.names(units[first]))
	}
	picture.parameters = taken
	return append(out, picture)
}

// wait keeps units without a picture for the next one, or gives a broken picture if they are
// not what may come so.
func (t *track) wait(out []arrived, picture arrived, before between, units [][]byte) []arrived {
	parameters := before.parameters
	taken, rest := parameters.learn(t.syntax, units)
	if slices.ContainsFunc(rest, func(unit []byte) bool { return !t.syntax.sound(unit, t.syntax.before) }) {
		return t.broken(out, picture, before)
	}
	if bad := before.doubts.replace(taken); bad > 0 {
		out = append(out, arrived{at: picture.at, bad: bad - 1}) // It counts for one itself.
	}
	if others := t.proven.others(taken); len(others) > 0 {
		before.doubts.add(doubt{others[0], 1})
	}
	before.parameters, before.units = parameters, append(before.units, rest...)
	t.between, t.missing = before, picture.missing
	return out
}

var errDamaged = errors.New("packets were lost")

// read gives the units of a picture.
func (t *track) read(g gathered) ([][]byte, error) {
	if g.damaged || t.codec != video.JPEG && !t.syntax.entire(g.packets) {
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

func h264Track(f *format.H264) (*track, error) {
	return unitsTrack(video.H264, f, syntax264, units(f.CreateDecoder), f.SPS, f.PPS)
}

func h265Track(f *format.H265) (*track, error) {
	return unitsTrack(video.H265, f, syntax265, units(f.CreateDecoder), f.VPS, f.SPS, f.PPS)
}

// unitsTrack is a track of pictures in units, with the parameters of the description.
func unitsTrack(codec video.Codec, f format.Format, s syntax, unpacker func() (unpack, error), parameters ...[]byte) (*track, error) {
	t := &track{codec: codec, format: f, syntax: s, unpacker: unpacker}
	described, _ := t.parameters.learn(s, present(parameters...))
	t.between.parameters = t.parameters
	t.proven.add(described)
	_, err := unpacker()
	return t, err
}

// units makes an unpacker of gortsplib's. It leaves out the timestamp, which is that of all
// the packets.
func units[D interface {
	Decode2(*rtp.Packet) ([][]byte, uint32, error)
}](create func() (D, error)) func() (unpack, error) {
	return func() (unpack, error) {
		decoder, err := create()
		if err != nil {
			return nil, err
		}
		return func(p *rtp.Packet) ([][]byte, error) {
			units, _, err := decoder.Decode2(p)
			return units, err
		}, nil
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
