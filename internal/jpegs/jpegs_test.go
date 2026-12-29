package jpegs

import (
	"bytes"
	"image"
	"image/jpeg"
	"slices"
	"strings"
	"testing"
)

func picture(t *testing.T, side int) []byte {
	t.Helper()
	m := image.NewGray(image.Rect(0, 0, side, side))
	for i := range m.Pix {
		m.Pix[i] = byte(i * i) // Rough, so that its scan has the byte 0xff.
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, m, nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// within returns the JPEG with another in a segment of its own, as a thumbnail.
func within(outer, inner []byte) []byte {
	size := len(inner) + 2
	return slices.Concat(Start, []byte{0xff, 0xe1, byte(size >> 8), byte(size)}, inner, outer[2:])
}

func TestSplitGivesEachJPEGWhole(t *testing.T) {
	a, b := picture(t, 64), picture(t, 96)
	filled := slices.Concat(Start, []byte{0xff, 0xff}, b[2:])
	restarts := slices.Concat(b[:len(b)-2], []byte{0xff, RST0, 1, 2, 0xff, RST7, 3}, b[len(b)-2:])
	want := [][]byte{within(b, a), a, filled, restarts, b}
	got, err := Split(slices.Concat(want[0], want[1], []byte{0, 0, 0}, want[2], want[3], want[4], []byte{0}))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(got, want, bytes.Equal) {
		t.Errorf("%d JPEGs that are not the %d there were", len(got), len(want))
	}
}

func TestSplitRefusesWhatIsNotWhole(t *testing.T) {
	whole := picture(t, 64)
	scan := bytes.Index(whole, []byte{0xff, SOS})
	for name, c := range map[string]struct {
		last []byte
		want string
	}{
		"text":                      {[]byte("hello"), "picture 2: not a JPEG"},
		"cut before a good one":     {slices.Concat(whole[:len(whole)-20], whole), "picture 2: JPEG cut"},
		"no end before a good one":  {slices.Concat(whole[:len(whole)-2], whole), "picture 2: JPEG cut"},
		"no scan before a good one": {slices.Concat(whole[:scan], whole), "picture 2: JPEG cut"},
		"no picture":                {[]byte{0xff, SOI, 0xff, EOI}, "picture 2: JPEG cut"},
		"no pixels":                 {slices.Concat(whole[:scan+2+8], whole[len(whole)-2:]), "picture 2: JPEG cut"},
		"no end":                    {whole[:len(whole)-2], "picture 2: JPEG cut"},
		"half an end":               {whole[:len(whole)-1], "picture 2: JPEG cut"},
		"half a segment":            {whole[:30], "picture 2: JPEG cut"},
		"half a marker":             {whole[:3], "picture 2: JPEG cut"},
		"half a length":             {whole[:5], "picture 2: JPEG cut"},
		"length too low":            {append(whole[:4:4], 0, 1, 0, 0), "picture 2: JPEG cut"},
		"no marker there":           {append(whole[:2:2], 1, 2, 3, 4), "picture 2: JPEG cut"},
	} {
		if _, err := Split(slices.Concat(whole, c.last)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", name, err, c.want)
		}
	}
}
