package video

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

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
	return split(t, "shades."+string(codec), codec)
}

// split takes the pictures of a file apart.
func split(t *testing.T, file string, codec Codec) [][]byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + file)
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
				m, _, err := d.Decode(data, time.Time{})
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
				if m, _, err := d.Decode(broken, time.Time{}); m != nil {
					t.Errorf("a picture from %d broken bytes, with %v", len(broken), err)
				}
			}
			if m, _, err := d.Decode(sent, time.Time{}); err != nil || m == nil {
				t.Fatal("no picture after broken ones:", err)
			}
		})
	}
}

func TestAPictureCutInItsMiddleIsNotGiven(t *testing.T) {
	for _, codec := range []Codec{JPEG, H264, H265} {
		sent := pictures(t, codec)
		for _, part := range []int{4, 3, 2} {
			d, err := NewDecoder(codec)
			if err != nil {
				t.Fatal(err)
			}
			cut := sent[1][:len(sent[1])-len(sent[1])/part]
			// The tenth one needs no other, and the next one only that.
			for i, data := range [][]byte{sent[0], cut, sent[10], sent[11]} {
				m, captured, err := d.Decode(data, time.Unix(int64(i), 0))
				if good := i != 1; (m != nil) != good || (err == nil) != good || good && captured.Unix() != int64(i) {
					t.Errorf("%s without its last 1/%d: picture %d gave one: %v, with the time of %d and %v", codec, part, i, m != nil, captured.Unix(), err)
				}
			}
			d.Close()
		}
	}
}

// The file has a second of the same flat pictures, two of each three out of order:
//
//	ffmpeg -f lavfi -i "color=black:s=320x180:r=30,geq=lum='40+40*mod(N,5)':cb=128:cr=128" -frames:v 7 \
//	  -c:v libx264 -threads 1 -g 30 -bf 2 -x264-params b-adapt=0:b-pyramid=none:scenecut=0 reordered.h264
func TestAPictureWithACutPartIsNotGiven(t *testing.T) {
	// One picture in three slices, after its parameters and a comment.
	//
	//	ffmpeg -f lavfi -i color=white:s=320x180 -frames:v 1 -pix_fmt yuv420p -c:v libx264 \
	//	  -threads 1 -x264-params slices=3 -bf 0 slices.h264
	pictures(t, H264) // It skips the test if there is no FFmpeg.
	data, err := os.ReadFile("testdata/slices.h264")
	if err != nil {
		t.Fatal(err)
	}
	var units h264.AnnexB
	if err := units.Unmarshal(data); err != nil {
		t.Fatal(err)
	}
	decode := func(units [][]byte) (*image.RGBA, error) {
		d, err := NewDecoder(H264)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		data, err := h264.AnnexB(units).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		m, _, err := d.Decode(data, time.Now())
		return m, err
	}
	if m, err := decode(units); m == nil || err != nil {
		t.Fatalf("the picture gives %v", err)
	}
	for cut := len(units) - 3; cut < len(units); cut++ {
		for _, n := range []int{8, len(units[cut]) / 2, len(units[cut]) - 4} {
			damaged := slices.Clone(units)
			damaged[cut] = units[cut][:n]
			if m, err := decode(damaged); m != nil || err == nil {
				t.Errorf("a picture is given with %d bytes of %d in its part %d", n, len(units[cut]), cut)
			}
		}
	}
}

func TestPicturesOutOfOrderKeepTheirTimes(t *testing.T) {
	pictures(t, JPEG) // It skips the test without FFmpeg.
	d, err := NewDecoder(H264)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	next := 0
	for i, data := range split(t, "reordered.h264", H264) {
		shown := []int64{0, 3, 1, 2, 6, 4, 5}[i]
		m, captured, err := d.Decode(data, time.Unix(shown, 0))
		if err != nil {
			t.Fatal(err)
		}
		if m == nil {
			continue
		}
		want := (int(shade(next)) - 16) * 255 / 219
		if got := int(m.RGBAAt(width/2, height/2).G); captured.Unix() != int64(next) || got < want-10 || got > want+10 {
			t.Errorf("picture %d came out with the time of %d and shade %d, want %d", next, captured.Unix(), got, want)
		}
		next++
	}
	if next < 4 {
		t.Errorf("%d pictures of 7", next)
	}
}

// Those that are forgotten come out no more, and the ones that need them are whole.
func TestForgottenPicturesStayInTheDecoderForTheOthers(t *testing.T) {
	pictures(t, H264) // It skips the test without FFmpeg.
	d, err := NewDecoder(H264)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shown := []int64{0, 3, 1, 2, 6, 4, 5}
	var out []int64
	forgotten := 0
	for i, data := range split(t, "reordered.h264", H264) {
		if i == 3 {
			forgotten = d.Forget()
		}
		m, captured, err := d.Decode(data, time.Unix(shown[i], 0))
		if err != nil {
			t.Fatal(err)
		}
		if m == nil {
			continue
		}
		out = append(out, captured.Unix())
		want := (int(shade(int(captured.Unix()))) - 16) * 255 / 219
		if got := int(m.RGBAAt(width/2, height/2).G); got < want-10 || got > want+10 {
			t.Errorf("picture %d has shade %d, want %d", captured.Unix(), got, want)
		}
	}
	// The second to come is shown the fourth, and was forgotten as it waited.
	if forgotten == 0 || slices.Contains(out[1:], 3) || !slices.Contains(out, 2) || !slices.Contains(out, 4) {
		t.Errorf("%d forgotten and %v came out", forgotten, out)
	}
}

// The file has ten of the same pictures, and a whole one each five. The decoder holds two, so
// that the next whole one brings out both:
//
//	ffmpeg -f lavfi -i "color=black:s=320x180:r=30,geq=lum='40+40*mod(N,5)':cb=128:cr=128" \
//	  -frames:v 10 -pix_fmt yuv420p -c:v libx265 -x265-params \
//	  bframes=3:b-adapt=0:b-pyramid=1:keyint=5:min-keyint=5:open-gop=0:scenecut=0:info=0 \
//	  reordered.h265
func TestOnlyTheNewestOfTwoPicturesIsGiven(t *testing.T) {
	pictures(t, H265) // It skips the test without FFmpeg.
	d, err := NewDecoder(H265)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var out []int64
	for i, data := range split(t, "reordered.h265", H265) {
		m, captured, err := d.Decode(data, time.Unix(int64(i), 0))
		if err != nil {
			t.Fatal(err)
		}
		if m != nil {
			out = append(out, captured.Unix())
		}
	}
	if dropped := d.Dropped(); !slices.Equal(out, []int64{0, 3, 2, 1, 5, 8, 7}) || dropped != 1 {
		t.Errorf("pictures %v came out and %d were dropped, want 0 3 2 1 5 8 7 and the one between 2 and 1", out, dropped)
	}
	d.Flush()
	if held, again := d.Dropped(), d.Dropped(); held != 2 || again != 0 {
		t.Errorf("%d and then %d were dropped at the end, want the two that waited, once", held, again)
	}
}

func TestADecoderForgetsWhatNeverComesOut(t *testing.T) {
	pictures(t, H265)
	d, err := NewDecoder(H265)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	sent := split(t, "reordered.h265", H265)
	for _, whole := range []int{0, 5} {
		// Its second bit tells the decoder to forget the pictures that have not come out.
		sent[whole][bytes.LastIndex(sent[whole], []byte{0, 0, 0, 1})+6] ^= 0x40
	}
	out, dropped := 0, 0
	for range 20 {
		for _, data := range sent {
			m, _, err := d.Decode(data, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if m != nil {
				out++
			}
			dropped += d.Dropped()
		}
	}
	if n := len(d.held); n > reordered {
		t.Errorf("it remembers %d pictures, want %d at most", n, reordered)
	}
	if d.Flush(); out != 120 || out+dropped+d.Dropped() != 200 {
		t.Errorf("%d pictures came out and %d were dropped before the end, want 120 of 200 and the rest", out, dropped)
	}
}

func TestEachPictureComesOutFailsOrIsDropped(t *testing.T) {
	for file, codec := range map[string]Codec{"shades.h264": H264, "shades.h265": H265, "reordered.h264": H264, "reordered.h265": H265, "open.h265": H265} {
		t.Run(file, func(t *testing.T) {
			pictures(t, codec) // Skips without FFmpeg.
			all := split(t, file, codec)
			for broken := range 1 << 6 { // Each way to break some of six.
				d, err := NewDecoder(codec)
				if err != nil {
					t.Fatal(err)
				}
				out, failed := 0, 0
				for i := range 6 {
					data := all[i]
					if broken>>i&1 == 1 {
						data = data[:len(data)*2/3]
					}
					m, _, err := d.Decode(data, time.Time{})
					if m != nil {
						out++
					}
					if err != nil {
						failed++
					}
				}
				d.Flush()
				if dropped := d.Dropped(); out+failed+dropped != 6 {
					t.Errorf("broken %06b: %d came out, %d failed and %d were dropped, of 6", broken, out, failed, dropped)
				}
				d.Close()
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
		if m, _, err := d.Decode(c.data, time.Time{}); err != nil || m.Rect.Size() != c.size {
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
