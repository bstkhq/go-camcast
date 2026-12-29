package video

import (
	"errors"
	"image"
	"strings"
	"testing"
	"time"
)

func spec(codec Codec) Spec {
	return Spec{Codec: codec, Width: width, Height: height, FPS: 10, Bitrate: 2_000_000, Encoder: processors[codec][0]}
}

// stream joins a picture's units as a decoder reads them.
func stream(units [][]byte) []byte {
	var out []byte
	for _, unit := range units {
		out = append(append(out, 0, 0, 0, 1), unit...)
	}
	return out
}

func TestEachPictureIsCompressedAtOnce(t *testing.T) {
	for _, codec := range []Codec{H264, H265} {
		for name, size := range map[string]image.Point{"as it is": {width, height}, "smaller": {160, 90}} {
			t.Run(string(codec)+" "+name, func(t *testing.T) {
				camera := pictures(t, JPEG)
				s := spec(codec)
				s.Width, s.Height = size.X, size.Y
				encoder, err := NewTranscoder(s)
				if err != nil {
					t.Fatal(err)
				}
				defer encoder.Close()
				decoder, err := NewDecoder(codec)
				if err != nil {
					t.Fatal(err)
				}
				defer decoder.Close()
				for i, jpeg := range camera {
					captured := time.Unix(int64(i), 0)
					out, err := encoder.Transcode(jpeg, captured)
					if err != nil || len(out) != 1 || !out[0].Captured.Equal(captured) {
						t.Fatalf("picture %d gave %d, with %v", i, len(out), err)
					}
					m, _, err := decoder.Decode(stream(out[0].Units), captured)
					if err != nil || m == nil || m.Rect.Size() != size {
						t.Fatalf("picture %d came out as %v, with %v", i, m, err)
					}
					if got := int(m.RGBAAt(size.X/2, size.Y/2).G); got < int(shade(i))-10 || got > int(shade(i))+10 {
						t.Fatalf("picture %d has shade %d, want %d", i, got, shade(i))
					}
				}
			})
		}
	}
}

func TestABrokenPictureIsNotTheEncodersFault(t *testing.T) {
	camera := pictures(t, JPEG)
	encoder, err := NewTranscoder(spec(H264))
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()
	for _, broken := range [][]byte{nil, []byte("no JPEG"), camera[0][:len(camera[0])/2]} {
		if out, err := encoder.Transcode(broken, time.Now()); !errors.Is(err, ErrPicture) || out != nil {
			t.Errorf("%d broken bytes gave %d pictures and %v", len(broken), len(out), err)
		}
	}
	if out, err := encoder.Transcode(camera[0], time.Now()); err != nil || len(out) != 1 {
		t.Errorf("%d pictures and %v after broken ones", len(out), err)
	}
}

func TestProbeSaysWhichEncoderWorksAndWhatViewersNeed(t *testing.T) {
	pictures(t, JPEG)
	for codec, want := range map[Codec]string{H264: "lib", H265: "libx265"} {
		s := spec(codec)
		s.Encoder = CPU
		encoder, units, err := Probe(s)
		if err != nil || !strings.HasPrefix(encoder, want) {
			t.Fatalf("%s: encoder %q and %v", codec, encoder, err)
		}
		if len(units) < 3 {
			t.Errorf("%s: %d units, want the parameters and a picture", codec, len(units))
		}
	}
}

func TestAnEncoderThatCannotWorkSaysWhy(t *testing.T) {
	pictures(t, JPEG)
	for encoder, want := range map[string]string{"nothing": "nothing: not in this FFmpeg", "mjpeg": "mjpeg: not of h264"} {
		s := spec(H264)
		s.Encoder = encoder
		if _, _, err := Probe(s); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v, want one with %q", err, want)
		}
	}
}

func TestAnEncoderIsChosenByWhatItDoes(t *testing.T) {
	for _, c := range []struct {
		codec Codec
		word  string
		works string
		tried string
	}{
		{H264, Auto, "h264_nvenc", "h264_nvenc"},
		{H264, "", "h264_amf", "h264_nvenc h264_qsv h264_amf"},
		{H265, Auto, "libx265", "hevc_nvenc hevc_qsv hevc_amf hevc_mf libx265"},
		{H265, GPU, "libx265", "hevc_nvenc hevc_qsv hevc_amf hevc_mf"},
		{H264, CPU, "libopenh264", "libx264 libopenh264"},
		{H264, "h264_qsv", "h264_qsv", "h264_qsv"},
	} {
		s := spec(c.codec)
		s.Encoder = c.word
		var tried []string
		encoder, units, err := probe(s, func(s Spec) ([][]byte, error) {
			if tried = append(tried, s.Encoder); s.Encoder != c.works {
				return nil, errors.New("busy")
			}
			return [][]byte{[]byte(s.Encoder)}, nil
		})
		if got := strings.Join(tried, " "); got != c.tried {
			t.Errorf("%s %q tries %s, want %s", c.codec, c.word, got, c.tried)
		}
		if strings.HasSuffix(c.tried, c.works) {
			if err != nil || encoder != c.works || string(units[0]) != c.works {
				t.Errorf("%s %q gives %s with the units of %s and %v, want %s", c.codec, c.word, encoder, units, err, c.works)
			}
		} else if err == nil || !strings.Contains(err.Error(), "hevc_mf: busy") {
			t.Errorf("%s %q gives %s and %v, want why none works", c.codec, c.word, encoder, err)
		}
	}
}
