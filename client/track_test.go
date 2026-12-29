package client

import (
	"testing"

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

func TestAPictureThatLostAPacketIsNeverWhole(t *testing.T) {
	for name, c := range map[string]struct {
		track    func() (*track, error)
		pictures [][][]byte
	}{
		"h264": {func() (*track, error) { return h264Track(&format.H264{PayloadTyp: 96, PacketizationMode: 1}) }, slices264},
		"h265": {func() (*track, error) { return h265Track(&format.H265{PayloadTyp: 96}) }, slices265},
	} {
		packets := packed(c.pictures)
		// With no packet lost, and then without each one.
		for missing := -1; missing < len(packets); missing++ {
			track, err := c.track()
			if err != nil {
				t.Fatal(err)
			}
			var got []bool
			for i, p := range packets {
				if i == missing {
					track.lost()
					continue
				}
				if picture, err := track.unpack(p); err != nil {
					t.Fatal(err)
				} else if picture != nil {
					got = append(got, picture.whole)
				}
			}
			// The start of another picture ends one that lost its last packet.
			if picture, _ := track.unpack(&rtp.Packet{Header: rtp.Header{Timestamp: 9000, Marker: true}, Payload: c.pictures[1][0]}); picture != nil {
				got = append(got, picture.whole)
			}
			whole := []bool{missing/3 != 0 || missing < 0, false, missing/3 != 2 || missing < 0}
			for i, want := range whole {
				if got[i] != want {
					t.Errorf("%s without packet %d: picture %d is whole: %v", name, missing, i, got[i])
				}
			}
		}
	}
}

func TestAPictureThatCannotBeReadIsSaidOnce(t *testing.T) {
	jpeg, err := jpegTrack(&format.MJPEG{})
	if err != nil {
		t.Fatal(err)
	}
	h264, err := h264Track(&format.H264{PayloadTyp: 96, PacketizationMode: 1})
	if err != nil {
		t.Fatal(err)
	}
	h265, err := h265Track(&format.H265{PayloadTyp: 96})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		track *track
		bad   []byte
		good  []byte // A slice that would make a picture on its own.
	}{
		"jpeg": {jpeg, []byte{1, 2, 3}, []byte{1, 2, 3}},
		"h264": {h264, []byte{0x18, 0, 9, 1}, slices264[0][0]},
		"h265": {h265, []byte{0x60, 1, 0, 9, 1}, slices265[0][0]},
	} {
		said := 0
		for i, payload := range [][]byte{c.bad, c.bad, c.good} {
			picture, err := c.track.unpack(&rtp.Packet{Header: rtp.Header{Timestamp: 3000, Marker: i > 0}, Payload: payload})
			if picture != nil {
				t.Errorf("%s: packet %d gave a picture", name, i)
			}
			if err != nil {
				said++
			}
		}
		if said != 1 {
			t.Errorf("%s: a picture that cannot be read was said %d times", name, said)
		}
	}
}

// packed puts each slice in a packet of its own.
func packed(pictures [][][]byte) []*rtp.Packet {
	var out []*rtp.Packet
	for i, slices := range pictures {
		for j, slice := range slices {
			out = append(out, &rtp.Packet{
				Header:  rtp.Header{Timestamp: uint32(3000 * i), Marker: j == len(slices)-1},
				Payload: slice,
			})
		}
	}
	return out
}
