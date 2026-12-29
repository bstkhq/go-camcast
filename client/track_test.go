package client

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"runtime"
	"slices"
	"testing"
	"time"
	"weak"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

// The slices of pictures. The first one of each picture says so in the bit after its head.
var slices264 = [][][]byte{
	{{0x65, 0x88, 1}, {0x65, 0x48, 2}, {0x65, 0x28, 3}},
	{{0x41, 0x88, 1}, {0x41, 0x48, 2}, {0x41, 0x28, 3}},
	{{0x65, 0x88, 1}, {0x65, 0x48, 2}, {0x65, 0x28, 3}},
}

var slices265 = [][][]byte{
	{{0x28, 1, 0x88}, {0x28, 1, 0x48}, {0x28, 1, 0x28}},
	{{0x02, 1, 0x88}, {0x02, 1, 0x48}, {0x02, 1, 0x28}},
	{{0x26, 1, 0x88}, {0x26, 1, 0x48}, {0x26, 1, 0x28}},
}

func track264(t *testing.T) *track {
	t.Helper()
	track, err := h264Track(&format.H264{PayloadTyp: 96, PacketizationMode: 1})
	if err != nil {
		t.Fatal(err)
	}
	return track
}

func track265(t *testing.T) *track {
	t.Helper()
	track, err := h265Track(&format.H265{PayloadTyp: 96})
	if err != nil {
		t.Fatal(err)
	}
	return track
}

// packed puts each slice in a packet of its own.
func packed(pictures [][][]byte, marks bool) []*rtp.Packet {
	var out []*rtp.Packet
	for i, slices := range pictures {
		for j, slice := range slices {
			out = append(out, packet(i, marks && j == len(slices)-1, slice))
		}
	}
	return out
}

func packet(picture int, last bool, payload []byte) *rtp.Packet {
	return &rtp.Packet{Header: rtp.Header{Timestamp: uint32(3000 * picture), Marker: last}, Payload: payload}
}

// see is what a viewer sees of the pictures that come: whole ones and those that need them.
func see(pictures []arrived, q *queue) []uint32 {
	var out []uint32
	for _, p := range pictures {
		q.add(p, time.Time{})
		if _, ok := q.pop(); ok {
			out = append(out, p.at/3000)
		}
	}
	return out
}

func TestAPictureThatLostAPacketIsNotSeenNorThoseThatNeedIt(t *testing.T) {
	for name, c := range map[string]struct {
		track  func(*testing.T) *track
		slices [][][]byte
	}{"h264": {track264, slices264}, "h265": {track265, slices265}} {
		for _, marks := range []bool{true, false} {
			packets := packed(c.slices, marks)
			// With no packet lost, and then without each one.
			for missing := -1; missing < len(packets); missing++ {
				track, q := c.track(t), newQueue(c.track(t).codec)
				var got []uint32
				for i, p := range packets {
					if i == missing {
						track.lost()
						continue
					}
					got = append(got, see(track.add(p, 0), q)...)
				}
				// The start of another picture ends one without marks, or without its last packet.
				got = append(got, see(track.add(packet(3, false, c.slices[1][0]), 0), q)...)
				want := []string{"[2]", "[0 2]", "[0 1]", "[0 1 2]"}[(missing+12)/3%4]
				if !marks && missing == 3 {
					want = "[2]" // For all it is known, the packet was the end of the one before.
				} else if !marks && missing == 6 {
					want = "[0]"
				}
				if fmt.Sprint(got) != want {
					t.Errorf("%s, marks %v, without packet %d: sees %v, want %s", name, marks, missing, got, want)
				}
			}
		}
	}
}

func TestAWholePictureDoesNotWaitAfterALoss(t *testing.T) {
	track, q := track264(t), newQueue("h264")
	see(track.add(packet(0, true, slices264[0][0]), 0), q)
	see(track.add(packet(1, false, slices264[1][0]), 0), q)
	track.lost()
	if got := see(track.add(packet(2, true, slices264[0][0]), 0), q); fmt.Sprint(got) != "[2]" {
		t.Errorf("sees %v with the packet of a whole picture, want that one", got)
	}
}

func TestAPictureThatCannotBeReadIsSaidOnceAndInItsPlace(t *testing.T) {
	jpeg, err := jpegTrack(&format.MJPEG{})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		track *track
		bad   []byte
		good  []byte // A slice that would make a picture on its own.
	}{
		"jpeg": {jpeg, []byte{1, 2, 3}, []byte{1, 2, 3}},
		"h264": {track264(t), []byte{0x18, 0, 9, 1}, slices264[0][0]},
		"h265": {track265(t), []byte{0x60, 1, 0, 9, 1}, slices265[0][0]},
	} {
		var got []arrived
		for i, payload := range [][]byte{c.bad, c.bad, c.good} {
			got = append(got, c.track.add(packet(1, i == 2, payload), 0)...)
		}
		if len(got) != 1 || got[0].data != nil {
			t.Errorf("%s: %+v, want one broken picture", name, got)
		}
	}

	// A picture without a mark is known to end only after the next one, which is broken.
	track, q := track264(t), newQueue("h264")
	var got []uint32
	for i, payload := range [][]byte{slices264[0][0], {0x18, 0, 9, 1}, slices264[1][0], slices264[1][0]} {
		got = append(got, see(track.add(packet(i, false, payload), 0), q)...)
	}
	if fmt.Sprint(got) != "[0]" {
		t.Errorf("sees %v, want only the one before the broken one", got)
	}
}

func TestATimestampThatComesBackIsAnotherPicture(t *testing.T) {
	track, q := track264(t), newQueue("h264")
	see(track.add(packet(0, true, []byte{0x18, 0, 9, 1}), 0), q)
	see(track.add(packet(1, true, slices264[0][0]), 0), q)
	if got := see(track.add(packet(0, true, slices264[0][0]), 0), q); len(got) != 1 {
		t.Error("a good picture is refused for the timestamp of a broken one")
	}
}

// Parameters of two sizes of picture, as x264 and x265 write them.
var (
	sequence1, picture1 = unit("6764000dacb40a0cfcf80880000003008000001e478a1550"), unit("68ef0fcb")
	sequence2, picture2 = unit("6764000bacb2051b6022000003000200000300781e285490"), unit("68ebc3cb22c0")
	video5, sequence5   = unit("40010c01ffff01600000030090000003000003003cba0240"), unit("42010101600000030090000003000003003ca00a080c1f3e5ba4a4c2f0168080000003008000000f04")
	picture5            = unit("4401c0718312")
)

func unit(text string) []byte {
	out, err := hex.DecodeString(text)
	if err != nil {
		panic(err)
	}
	return out
}

func TestParametersThatEndTooSoonAreADamagedPicture(t *testing.T) {
	track, err := h265Track(&format.H265{PayloadTyp: 96, VPS: video5, SPS: sequence5, PPS: picture5})
	if err != nil {
		t.Fatal(err)
	}
	if got := track.add(packet(0, true, unit("4401c0")), 0); len(got) != 1 || got[0].data != nil {
		t.Errorf("%+v, want a broken picture", got)
	}
}

func TestWhatHasNoPictureGoesWithTheNextOne(t *testing.T) {
	track := track264(t)
	comment := []byte{6, 5, 2, 7, 7, 0x80}
	for i, unit := range [][]byte{sequence1, picture1, comment} {
		if got := track.add(packet(i, true, unit), 0); len(got) > 0 {
			t.Fatalf("%+v of no picture", got)
		}
	}
	got := track.add(packet(3, true, slices264[0][0]), 0)
	if len(got) != 1 || !got[0].whole || !bytes.Contains(join(got[0].parameters.units()), sequence1) || !bytes.Contains(got[0].data, comment) {
		t.Errorf("%+v, want a whole picture with what came before it", got)
	}
}

func TestADamagedPartOfAPictureIsNotTakenForAnother(t *testing.T) {
	part4, part5 := unit("419a2740502097fffeb52a800042c0"), slices265[1][0]
	for name, c := range map[string]struct {
		track *track
		good  [][]byte // What may come between two pictures, and be no harm.
		part  []byte
		heads []byte // What the first byte of the part may turn into.
	}{
		"h264": {
			track264(t),
			[][]byte{{9, 0x10}, {6, 5, 1, 7, 0x80}, sequence1, picture1, {12, 0xff, 0xff, 0x80}, {10}, {11}},
			part4,
			[]byte{0x46, 0x06, 0x47, 0x48, 0x49, 0x4a, 0x0b, 0x0c, 0x4d, 0x58},
		},
		"h265": {
			track265(t),
			[][]byte{{70, 1, 0x50}, {78, 1, 5, 1, 7, 0x80}, video5, sequence5, picture5, {76, 1, 0xff, 0x80}, {72, 1}, {74, 1}},
			part5,
			[]byte{64, 66, 68, 70, 72, 74, 76, 78, 80, 96},
		},
	} {
		for i, unit := range c.good {
			if got := c.track.add(packet(i, true, unit), 0); len(got) > 0 {
				t.Errorf("%s: %x is taken for a damaged picture", name, unit)
			}
		}
		for i, head := range c.heads {
			damaged := append([]byte{head}, c.part[1:]...)
			if got := c.track.add(packet(100+i, true, damaged), 0); len(got) != 1 || got[0].data != nil {
				t.Errorf("%s: %x is not taken for a damaged picture", name, damaged)
			}
		}
	}
}

func TestAPartOfAPictureDamagedInItsMiddleBreaksIt(t *testing.T) {
	for name, c := range map[string]struct {
		track  *track
		slices [][]byte
		heads  []byte // What the first byte of a part may turn into.
		after  [][]byte
	}{
		"h264": {track264(t), slices264[1], []byte{0x06, 0x47, 0x48, 0x49, 0x0a, 0x0c, 0x4e, 0x58, 0xc1, 0x01, 0x42, 0x45}, [][]byte{{12, 0xff, 0x80}, {10}}},
		"h265": {track265(t), slices265[1], []byte{64, 66, 68, 70, 72, 76, 78, 80, 96, 0x82, 0x00, 0x26}, [][]byte{{80, 1, 5, 1, 7, 0x80}, {72, 1}}},
	} {
		add := func(i int, units ...[]byte) []arrived {
			var got []arrived
			for j, unit := range units {
				got = append(got, c.track.add(packet(i, j == len(units)-1, unit), 0)...)
			}
			return got
		}
		one, two, three := c.slices[0], c.slices[1], c.slices[2]
		for i, head := range c.heads {
			damaged := append([]byte{head}, two[1:]...)
			if got := add(i, one, damaged, three); len(got) != 1 || got[0].data != nil {
				t.Errorf("%s: a picture with %x in its middle is not broken", name, damaged)
			}
		}
		if got := add(100, two, three); len(got) != 1 || got[0].data != nil {
			t.Errorf("%s: a picture without its first part is not broken", name)
		}
		if got := add(101, append([][]byte{one, c.after[0], two, three}, c.after...)...); len(got) != 1 || got[0].data == nil {
			t.Errorf("%s: a picture with what may come after a part is broken", name)
		}
	}
}

func TestAPartWithoutItsEndBreaksThePicture(t *testing.T) {
	head4, head5 := []byte{0x5c}, []byte{0x62, 1}
	for name, c := range map[string]struct {
		track  *track
		slices [][]byte
		head   []byte // That of a packet with a piece of a slice.
		kind   byte
	}{
		"h264": {track264(t), slices264[1], head4, 1},
		"h265": {track265(t), slices265[1], head5, 1},
	} {
		piece := func(flags byte) []byte { return append(slices.Clone(c.head), flags|c.kind, 0x48, 7) }
		one, two, three := c.slices[0], c.slices[1], c.slices[2]
		for i, x := range []struct {
			payloads [][]byte
			good     bool
		}{
			{[][]byte{one, piece(0x80), piece(0), piece(0x40), three}, true},
			{[][]byte{one, piece(0xc0), three}, name == "h264"}, // Some cameras send a small slice so.
			{[][]byte{one, piece(0x80), three}, false},
			{[][]byte{one, piece(0x80), piece(0), three}, false},
			{[][]byte{one, piece(0x80), piece(0x80), piece(0x40), three}, false},
			{[][]byte{one, piece(0x40), three}, false},
			{[][]byte{one, two, piece(0x80)}, false},
		} {
			var got []arrived
			for j, payload := range x.payloads {
				p := packet(i, j == len(x.payloads)-1, payload)
				p.SequenceNumber = uint16(j)
				got = append(got, c.track.add(p, 0)...)
			}
			if len(got) != 1 || (got[0].data != nil) != x.good {
				t.Errorf("%s %d: %+v, want one picture, good: %v", name, i, got, x.good)
			}
		}
	}
}

func TestTheTwoFieldsOfAPictureMayBeOfDifferentKinds(t *testing.T) {
	track := track264(t)
	var got []arrived
	for i, unit := range [][]byte{slices264[0][0], slices264[0][1], slices264[1][0], slices264[1][1]} {
		got = append(got, track.add(packet(0, i == 3, unit), 0)...)
	}
	if len(got) != 1 || got[0].data == nil || !got[0].whole {
		t.Errorf("%+v, want one whole picture", got)
	}
}

func TestTheNewestParametersGoWithEachWholePicture(t *testing.T) {
	track, err := h264Track(&format.H264{PayloadTyp: 96, PacketizationMode: 1, SPS: sequence1, PPS: picture1})
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		came [][]byte
		want [][]byte
	}{
		{nil, [][]byte{sequence1, picture1}},
		{[][]byte{sequence2, picture2}, [][]byte{sequence2, picture2}},
		{nil, [][]byte{sequence2, picture2}},
		{[][]byte{{0x68, 1}}, [][]byte{sequence2, picture2}},       // One that nobody can read.
		{[][]byte{{0x68, 0x88}}, [][]byte{sequence2, picture2}},    // One of a sequence that never came.
		{[][]byte{{0x67, 0x88, 1}}, [][]byte{sequence2, picture2}}, // A sequence that ends too soon.
		{[][]byte{picture1}, [][]byte{sequence2, picture1}},
	} {
		units := append(slices.Clone(c.came), slices264[0][0])
		var got []arrived
		for j, unit := range units {
			got = append(got, track.add(packet(i, j == len(units)-1, unit), 0)...)
		}
		if want := join(c.want); len(got) != 1 || !got[0].whole || !bytes.Equal(join(got[0].parameters.units()), want) {
			t.Errorf("picture %d: %+v, want one with %x", i, got, want)
		}
	}
}

func TestParametersOnTheirOwnAreForAWholePictureUntilOneProvesThem(t *testing.T) {
	whole := unit("658880")
	// Some that no picture names.
	unused := unit("687c")
	for name, c := range map[string]struct {
		units  [][]byte
		reads  bool // A whole picture can be read with what came.
		want   string
		broken int
	}{
		"good":   {[][]byte{sequence1, picture1, whole, picture1, slices264[1][0], picture2, slices264[1][0], whole}, true, "[2 4 7]", 1},
		"bad":    {[][]byte{sequence1, picture1, whole, picture1, slices264[1][0], whole, slices264[1][0]}, false, "[2 5 6]", 1},
		"unused": {[][]byte{sequence1, picture1, unused, whole, unused, slices264[1][0], whole}, true, "[3 6]", 1},
	} {
		track, q := track264(t), newQueue("h264")
		var got []uint32
		broken := 0
		for i, unit := range c.units {
			for _, p := range track.add(packet(i, true, unit), 0) {
				broken += p.bad
				if p.data == nil {
					broken++
				}
				if p.whole && c.reads {
					track.proven.add(p.names)
				}
				got = append(got, see([]arrived{p}, q)...)
			}
		}
		if fmt.Sprint(got) != c.want || broken != c.broken {
			t.Errorf("%s: sees %v and %d broken, want %s and %d", name, got, broken, c.want, c.broken)
		}
	}
}

func TestNothingIsKeptForEachOfManyParameters(t *testing.T) {
	track, q := track264(t), newQueue("h264")
	see(track.add(packet(0, true, sequence1), 0), q)
	const times = 100000
	for i := range times {
		if got := track.add(packet(1+i, true, picture1), 0); len(got) > 0 {
			t.Fatalf("%+v of no picture", got)
		}
	}
	if kept := len(track.between.units) + len(track.between.parameters) + len(track.between.doubts); kept > 4 {
		t.Errorf("%d units are kept, want 2, and two doubts", kept)
	}
	got := track.add(packet(times+1, true, slices264[1][0]), 0)
	if len(got) != 1 || q.add(got[0], time.Time{}) != times+2 {
		t.Errorf("%d pictures, want one that skips all of them", len(got))
	}
}

func TestWhatComesBetweenPicturesHasAnEndToo(t *testing.T) {
	// One of kind 5, whose size takes a byte for each 255.
	track, comment := track264(t), []byte{6, 5}
	comment = append(append(append(comment, bytes.Repeat([]byte{0xff}, 4112)...), 0), bytes.Repeat([]byte{7}, 4112*255)...)
	comment = append(comment, 0x80)
	broken := 0
	for i := range 40 {
		for _, p := range append(track.add(packet(2*i, true, comment), 0), track.add(packet(2*i+1, true, []byte{6, 1, 0, 0x80}), 0)...) {
			if p.data == nil {
				broken++
			}
		}
	}
	if broken != 2 {
		t.Errorf("%d broken pictures in 40 MB of comments, want one each 16", broken)
	}
	if got := track.add(packet(100, true, slices264[0][0]), 0); len(got) != 1 || len(got[0].data) > largest {
		t.Errorf("%d pictures, want one of up to %d bytes", len(got), largest)
	}
}

func TestAnEndlessPictureIsBroken(t *testing.T) {
	track := track264(t)
	var pieces []weak.Pointer[byte]
	for range 40 {
		piece := make([]byte, 1<<20)
		piece[0] = 0x41
		pieces = append(pieces, weak.Make(&piece[0]))
		if got := track.add(packet(0, false, piece), 0); len(got) > 0 {
			t.Fatalf("%d pictures of one without end", len(got))
		}
	}
	runtime.GC()
	kept := 0
	for _, piece := range pieces {
		if piece.Value() != nil {
			kept++
		}
	}
	if kept > 17 {
		t.Errorf("%d MB of it are kept, want 17 at most", kept)
	}
	if got := track.add(packet(1, true, slices264[0][0]), 0); len(got) != 2 || got[0].data != nil || got[1].data == nil {
		t.Errorf("%d pictures, want a broken one and a good one", len(got))
	}
}

// flat is the packets of a JPEG of one shade.
func flat(t *testing.T, picture int, shade uint8) []*rtp.Packet {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, 800, 600))
	draw.Draw(m, m.Rect, image.NewUniform(color.Gray{shade}), image.Point{}, draw.Src)
	var data bytes.Buffer
	if err := jpeg.Encode(&data, m, nil); err != nil {
		t.Fatal(err)
	}
	encoder, err := (&format.MJPEG{}).CreateEncoder()
	if err != nil {
		t.Fatal(err)
	}
	packets, err := encoder.Encode(data.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(packets) < 4 {
		t.Fatalf("a JPEG of %d packets, want some more", len(packets))
	}
	for _, p := range packets {
		p.Timestamp = uint32(3000 * picture)
	}
	return packets
}

func TestTwoJPEGsAreNeverMixed(t *testing.T) {
	one, two := flat(t, 0, 40), flat(t, 1, 216)
	for name, c := range map[string]struct {
		packets []*rtp.Packet // Nil where one was lost.
		broken  int
		seen    string
	}{
		"the end of one and the start of the other": {append(append([]*rtp.Packet{one[0]}, nil), two[1:]...), 2, "[]"},
		"the end of one": {append(append(append([]*rtp.Packet{}, one[:len(one)-1]...), nil), two...), 1, "[1]"},
		"none":           {append(append([]*rtp.Packet{}, one...), two...), 0, "[0 1]"},
	} {
		track, err := jpegTrack(&format.MJPEG{})
		if err != nil {
			t.Fatal(err)
		}
		q, broken := newQueue(track.codec), 0
		var got []uint32
		for _, p := range c.packets {
			if p == nil {
				track.lost()
				continue
			}
			pictures := track.add(p, 0)
			for _, a := range pictures {
				if a.data == nil {
					broken++
				}
			}
			got = append(got, see(pictures, q)...)
		}
		if broken != c.broken || fmt.Sprint(got) != c.seen {
			t.Errorf("without %s: %d broken and sees %v, want %d and %s", name, broken, got, c.broken, c.seen)
		}
	}
}
