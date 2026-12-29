package video

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"os"
	"strings"
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
)

const width, height = 320, 180

// shade tells picture i from the ones next to it.
func shade(i int) uint8 { return uint8(40 + i%5*40) }

// pictures are flat ones, each in its shade. FFmpeg made the files, for H.265 with libx265:
//
//	ffmpeg -f lavfi -i "color=black:s=320x180:r=30,geq=lum='40+40*mod(N,5)':cb=128:cr=128" \
//	  -frames:v 20 -c:v libx264 -tune zerolatency -threads 1 -g 10 -bf 0 shades.h264
func pictures(t *testing.T, codec Codec) [][]byte {
	t.Helper()
	if err := Load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
	if codec == JPEG {
		return jpegs(t)
	}
	data, err := os.ReadFile("testdata/shades." + string(codec))
	if err != nil {
		t.Fatal(err)
	}
	var units h264.AnnexB // H.265 separates its units in the same way.
	if err := units.Unmarshal(data); err != nil {
		t.Fatal(err)
	}
	out := [][]byte{nil}
	for _, unit := range units {
		last := len(out) - 1
		out[last] = append(append(out[last], 0, 0, 0, 1), unit...)
		if kind := unit[0] & 31; codec == H264 && kind <= 5 || codec == H265 && unit[0]>>1&63 < 32 {
			out = append(out, nil) // Each picture is in one unit, after its parameters.
		}
	}
	return out[:len(out)-1]
}

func jpegs(t *testing.T) [][]byte {
	t.Helper()
	out := make([][]byte, 20)
	for i := range out {
		m := image.NewRGBA(image.Rect(0, 0, width, height))
		draw.Draw(m, m.Rect, image.NewUniform(color.Gray{shade(i)}), image.Point{}, draw.Src)
		var data bytes.Buffer
		if err := jpeg.Encode(&data, m, nil); err != nil {
			t.Fatal(err)
		}
		out[i] = data.Bytes()
	}
	return out
}

func TestADecoderGivesEachPictureAtOnce(t *testing.T) {
	for _, codec := range []Codec{JPEG, H264, H265} {
		t.Run(string(codec), func(t *testing.T) {
			sent := pictures(t, codec)
			if len(sent) != 20 {
				t.Fatalf("%d pictures, want 20", len(sent))
			}
			d, err := NewDecoder(codec)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			for i, data := range sent {
				m, err := d.Decode(data)
				if err != nil || m == nil {
					t.Fatalf("picture %d of %d bytes gave none: %v", i, len(data), err)
				}
				if m.Rect.Size() != image.Pt(width, height) {
					t.Fatalf("picture %d is of %v", i, m.Rect.Size())
				}
				// The luma of video starts at 16, and that of a JPEG at 0.
				want := int(shade(i))
				if codec != JPEG {
					want = (want - 16) * 255 / 219
				}
				if got := int(m.RGBAAt(width/2, height/2).G); got < want-10 || got > want+10 {
					t.Fatalf("picture %d has shade %d, want %d", i, got, want)
				}
			}
		})
	}
}

func TestADecoderGoesOnAfterABrokenPicture(t *testing.T) {
	for _, codec := range []Codec{JPEG, H264, H265} {
		t.Run(string(codec), func(t *testing.T) {
			sent := pictures(t, codec)[0]
			d, err := NewDecoder(codec)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			for _, broken := range [][]byte{nil, {0}, []byte("\r\n--part\r\nContent-Length: 9\r\n\r\n"), sent[:len(sent)/3]} {
				if m, err := d.Decode(broken); m != nil {
					t.Errorf("a picture from %d broken bytes, with %v", len(broken), err)
				}
			}
			if m, err := d.Decode(sent); err != nil || m == nil {
				t.Fatal("no picture after broken ones:", err)
			}
		})
	}
}

func TestADecoderFollowsAChangeOfSize(t *testing.T) {
	sent := pictures(t, JPEG)[0]
	d, err := NewDecoder(JPEG)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var small bytes.Buffer
	if err := jpeg.Encode(&small, image.NewRGBA(image.Rect(0, 0, 64, 48)), nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		data []byte
		size image.Point
	}{{sent, image.Pt(width, height)}, {small.Bytes(), image.Pt(64, 48)}, {sent, image.Pt(width, height)}} {
		if m, err := d.Decode(c.data); err != nil || m.Rect.Size() != c.size {
			t.Fatalf("%v and %v, want a picture of %v", m, err, c.size)
		}
	}
}

func TestAnUnknownCodecSaysSo(t *testing.T) {
	pictures(t, JPEG)
	if _, err := NewDecoder("png"); err == nil || !strings.Contains(err.Error(), "png") {
		t.Errorf("error %v, want that there is no decoder of png", err)
	}
}
