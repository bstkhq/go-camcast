package video

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"maps"
	"time"
	"unsafe"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bstkhq/go-ffmpeg-ffi/avcodec"
	"github.com/bstkhq/go-ffmpeg-ffi/avutil"
	"github.com/bstkhq/go-ffmpeg-ffi/swscale"
)

// ErrPicture is why a camera's picture cannot be compressed when the encoder is not to blame,
// and the next one may be.
var ErrPicture = errors.New("broken picture")

// Compressed is a picture for a decoder.
type Compressed struct {
	Units    [][]byte // As H.264 and H.265 call the parts of a picture.
	Captured time.Time
}

// Transcoder compresses a camera's JPEGs again, for one goroutine at a time.
type Transcoder struct {
	spec   Spec
	jpegs  *Decoder
	codec  avcodec.Context
	packet avcodec.Packet
	frame  avutil.Frame
	scaler scaler
	count  int64
	inside map[int64]time.Time // When the pictures that the encoder holds were captured.
}

// NewTranscoder opens the encoder of the spec, which is one by FFmpeg's name.
func NewTranscoder(spec Spec) (*Transcoder, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	t := &Transcoder{spec: spec, inside: map[int64]time.Time{}}
	if err := t.open(); err != nil {
		t.Close()
		return nil, err
	}
	return t, nil
}

func (t *Transcoder) open() error {
	var err error
	if t.codec, err = openEncoder(t.spec); err != nil {
		return err
	}
	if t.jpegs, err = NewDecoder(JPEG); err != nil {
		return err
	}
	if t.packet, t.frame = avcodec.PacketAlloc(), avutil.FrameAlloc(); t.packet == nil || t.frame == nil {
		return errMemory
	}
	return nil
}

// Close releases what the transcoder holds.
func (t *Transcoder) Close() {
	if t.jpegs != nil {
		t.jpegs.Close()
	}
	t.scaler.close()
	avutil.FrameFree(&t.frame)
	avcodec.PacketFree(&t.packet)
	avcodec.FreeContext(&t.codec)
}

// Transcode takes a camera's picture and gives those that the encoder has ready: that one, or
// none or older ones if it holds pictures back.
func (t *Transcoder) Transcode(data []byte, captured time.Time) ([]Compressed, error) {
	number, err := t.jpegs.decode(data, captured)
	if err == nil && number < 0 {
		err = errors.New("nothing in it")
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPicture, err)
	}
	delete(t.jpegs.held, number)
	defer avutil.FrameUnref(t.jpegs.frame)
	if err := t.convert(); err != nil {
		return nil, err
	}
	defer avutil.FrameUnref(t.frame)
	avutil.SetFramePTS(t.frame, t.count)
	t.inside[t.count] = captured
	t.count++
	if err := avcodec.SendFrame(t.codec, t.frame); err != nil {
		return nil, err
	}
	return t.receive()
}

// convert leaves the picture in the size and pixels the encoder takes.
func (t *Transcoder) convert() error {
	to := shape{t.spec.Width, t.spec.Height, pixels(t.spec.Encoder)}
	if err := t.scaler.prepare(shapeOf(t.jpegs.frame), to); err != nil {
		return err
	}
	avutil.SetFrameWidth(t.frame, int32(to.width))
	avutil.SetFrameHeight(t.frame, int32(to.height))
	avutil.SetFrameFormat(t.frame, int32(to.format))
	if err := avutil.FrameGetBufferErr(t.frame, 0); err != nil {
		return err
	}
	if rows := swscale.ScaleFrame(t.scaler.ctx, t.frame, t.jpegs.frame); rows < 0 {
		return fmt.Errorf("FFmpeg cannot convert the picture: %d", rows)
	}
	return nil
}

// receive takes all that the encoder has ready.
func (t *Transcoder) receive() ([]Compressed, error) {
	var out []Compressed
	for {
		err := avcodec.ReceivePacket(t.codec, t.packet)
		if avutil.IsAgain(err) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		picture, err := t.take()
		if err != nil {
			return nil, err
		}
		out = append(out, picture)
	}
}

// take gives the picture in the packet and leaves it empty.
func (t *Transcoder) take() (Compressed, error) {
	defer avcodec.PacketUnref(t.packet)
	data := unsafe.Slice((*byte)(avcodec.GetPacketData(t.packet)), avcodec.GetPacketSize(t.packet))
	var units h264.AnnexB // H.265 separates its units in the same way.
	if err := units.Unmarshal(bytes.Clone(data)); err != nil {
		return Compressed{}, err
	}
	number := avcodec.GetPacketPTS(t.packet)
	captured := t.inside[number]
	// None comes out of order, so an older one that is still here was dropped by the encoder.
	maps.DeleteFunc(t.inside, func(inside int64, _ time.Time) bool { return inside <= number })
	return Compressed{units, captured}, nil
}

// Probe finds the first encoder of the spec that works on this computer, and the units of a
// picture of it, with the parameters that a viewer needs before the first one.
func Probe(spec Spec) (encoder string, units [][]byte, err error) {
	if err := Load(); err != nil {
		return "", nil, err
	}
	return probe(spec, try)
}

func probe(spec Spec, try func(Spec) ([][]byte, error)) (encoder string, units [][]byte, err error) {
	names := candidates(spec)
	failures := make([]error, 0, len(names))
	for _, spec.Encoder = range names {
		units, err := try(spec)
		if err == nil {
			return spec.Encoder, units, nil
		}
		failures = append(failures, fmt.Errorf("%s: %w", spec.Encoder, err))
	}
	return "", nil, fmt.Errorf("no %s encoder: %w", spec.Codec, errors.Join(failures...))
}

// try compresses a black picture. An encoder may open and fail only then.
func try(spec Spec) ([][]byte, error) {
	t, err := NewTranscoder(spec)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	var black bytes.Buffer
	if err := jpeg.Encode(&black, image.NewYCbCr(image.Rect(0, 0, 64, 64), image.YCbCrSubsampleRatio420), nil); err != nil {
		return nil, err
	}
	for range spec.FPS {
		if pictures, err := t.Transcode(black.Bytes(), time.Time{}); err != nil {
			return nil, err
		} else if len(pictures) > 0 {
			return pictures[0].Units, nil
		}
	}
	return nil, errors.New("it gives no picture")
}
