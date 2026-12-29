package jpegrtp

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"slices"
	"strings"
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/format"

	"github.com/bstkhq/go-camcast/internal/jpegs"
)

// picture is a JPEG as Go writes them: 4:2:0 and the standard tables.
func picture(t *testing.T, width, height int) []byte {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			m.Set(x, y, color.RGBA{uint8(x), uint8(y), uint8(x * y), 255})
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, m, nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// withSegment adds a segment after the start of the image.
func withSegment(data []byte, marker byte, body string) []byte {
	out := append([]byte{}, data[:2]...)
	out = append(out, 0xff, marker, 0, byte(len(body)+2))
	return append(append(out, body...), data[2:]...)
}

// travel sends the JPEG through RTP and returns what arrives.
func travel(t *testing.T, data []byte) []byte {
	t.Helper()
	encoder, err := (&format.MJPEG{}).CreateEncoder()
	if err != nil {
		t.Fatal(err)
	}
	packets, err := encoder.Encode(data)
	if err != nil {
		t.Fatal(err)
	}
	decoder, err := (&format.MJPEG{}).CreateDecoder()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range packets[:len(packets)-1] {
		if _, err := decoder.Decode(p); err == nil {
			t.Fatal("a picture before its last packet")
		}
	}
	arrived, err := decoder.Decode(packets[len(packets)-1])
	if err != nil {
		t.Fatal(err)
	}
	return arrived
}

func pixels(t *testing.T, data []byte) *image.YCbCr {
	t.Helper()
	m, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return m.(*image.YCbCr)
}

func TestACamerasJPEGTravelsWithoutChangingAPixel(t *testing.T) {
	original := picture(t, 320, 240)
	want := pixels(t, original)
	first := bytes.Index(original, []byte{0xff, jpegs.DHT})
	for name, camera := range map[string][]byte{
		"as it is":                original,
		"with a segment":          withSegment(original, 0xef, "a camera says"), // An odd length.
		"with fill":               slices.Concat(original[:2], []byte{0xff}, original[2:first], []byte{0xff, 0xff}, original[first:]),
		"with an empty interval":  withSegment(original, jpegs.DRI, "\x00\x00"),
		"with zeros after it":     append(bytes.Clone(original), 0, 0, 0, 0),
		"without its last marker": original[:len(original)-2],
	} {
		stripped, err := Strip(camera)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got := pixels(t, travel(t, stripped))
		if !bytes.Equal(got.Y, want.Y) || !bytes.Equal(got.Cb, want.Cb) || !bytes.Equal(got.Cr, want.Cr) {
			t.Errorf("%s: the picture that arrives is not the camera's", name)
		}
	}
}

func TestStripKeepsARestartInterval(t *testing.T) {
	stripped, err := Strip(withSegment(picture(t, 64, 48), jpegs.DRI, "\x00\x04"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(stripped, []byte{0xff, jpegs.DRI, 0, 4, 0, 4}) {
		t.Error("the interval is lost")
	}
}

// changed returns the JPEG with a byte of a segment's body set.
func changed(data []byte, marker byte, at int, to byte) []byte {
	out := bytes.Clone(data)
	out[bytes.Index(out, []byte{0xff, marker})+4+at] = to
	return out
}

func TestStripSaysWhyAPictureCannotTravel(t *testing.T) {
	good := picture(t, 64, 48)
	progressive := bytes.Clone(good)
	progressive[bytes.Index(progressive, []byte{0xff, jpegs.SOF0})+1] = 0xc2
	frame := bytes.Index(good, []byte{0xff, jpegs.SOF0})
	table := bytes.Index(good, []byte{0xff, jpegs.DHT})
	scan := bytes.Index(good, []byte{0xff, jpegs.SOS})
	for name, c := range map[string]struct {
		data []byte
		want string
	}{
		"empty":                  {nil, "not a JPEG"},
		"cut":                    {good[:100], "cut"},
		"no marker":              {slices.Concat(good[:table], []byte{0, 0, 0, 0}), "cut"},
		"own tables":             {changed(good, jpegs.DHT, 17, 9), "Huffman"},
		"half a table":           {withSegment(good, jpegs.DHT, "\x00"), "cut"},
		"table without values":   {withSegment(good, jpegs.DHT, "\x00\x00\x01\x05\x01\x01\x01\x01\x01\x01\x00\x00\x00\x00\x00\x00\x00"), "cut"},
		"half an interval":       {withSegment(good, jpegs.DRI, "\x04"), "cut"},
		"progressive":            {progressive, "baseline"},
		"grey":                   {changed(good, jpegs.SOF0, 5, 1), "three components"},
		"4:4:4":                  {changed(good, jpegs.SOF0, 7, 0x11), "4:2:0"},
		"no size":                {slices.Concat(good[:frame], good[frame+2+17:]), "without a size"},
		"no width":               {changed(good, jpegs.SOF0, 4, 0), "without a size"},
		"no height":              {changed(good, jpegs.SOF0, 2, 0), "without a size"},
		"4K":                     {picture(t, 2048, 16), "2040"},
		"odd size":               {picture(t, 60, 48), "multiples of 8"},
		"other tables per part":  {changed(good, jpegs.SOS, 4, 0), "usual tables"},
		"other order":            {changed(changed(good, jpegs.SOS, 3, 3), jpegs.SOS, 5, 2), "usual tables"},
		"scan with nothing":      {slices.Concat(good[:scan+2+12], good[len(good)-2:]), "cut"},
		"nothing after the scan": {good[:scan+2+12], "cut"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Strip(c.data); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Strip = %v, want an error about %q", err, c.want)
			}
		})
	}
}

func TestOnlySizesThatRTPCarriesAreAccepted(t *testing.T) {
	for _, c := range []struct {
		width, height int
		want          string
	}{
		{1920, 1080, ""},
		{2040, 8, ""},
		{2048, 1080, "up to 2040"},
		{1080, 2048, "up to 2040"},
		{321, 240, "multiples of 8"},
		{320, 241, "multiples of 8"},
		{0, 240, "without a size"},
		{-8, 240, "without a size"},
		{320, -8, "without a size"},
	} {
		if err := CheckSize(c.width, c.height); (err != nil) != (c.want != "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%dx%d: error %v, want one about %q", c.width, c.height, err, c.want)
		}
	}
}
