package video

import (
	"fmt"
	"image"
	"runtime"
	"unsafe"

	"github.com/bstkhq/go-ffmpeg-ffi/avcodec"
	"github.com/bstkhq/go-ffmpeg-ffi/avutil"
	"github.com/bstkhq/go-ffmpeg-ffi/swscale"
)

// Decoder turns compressed pictures into Go's, for one goroutine at a time.
type Decoder struct {
	codec  avcodec.Context
	feed   *feed
	frame  avutil.Frame
	scaler scaler
}

// NewDecoder opens a decoder. It fails where FFmpeg's libraries are missing.
func NewDecoder(codec Codec) (*Decoder, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	d := &Decoder{}
	if err := d.open(codec); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func (d *Decoder) open(codec Codec) error {
	found := avcodec.FindDecoder(ids[codec])
	if found == nil {
		return fmt.Errorf("FFmpeg has no %s decoder", codec)
	}
	// Slices keep no picture back, as threads by picture would.
	options := map[string]string{"threads": "4", "thread_type": "slice", "flags": "low_delay"}
	if codec == JPEG {
		// By default FFmpeg gives a picture cut in its middle as good.
		options = map[string]string{"err_detect": "explode"}
	}
	var err error
	if d.codec, err = open(found, options); err != nil {
		return err
	}
	if d.frame = avutil.FrameAlloc(); d.frame == nil {
		return errMemory
	}
	d.feed, err = newFeed()
	return err
}

// Close releases what the decoder holds. The pictures it gave stay valid.
func (d *Decoder) Close() {
	d.scaler.close()
	avutil.FrameFree(&d.frame)
	if d.feed != nil {
		d.feed.close()
	}
	avcodec.FreeContext(&d.codec)
}

// Decode gives the picture, or none while the decoder waits for more.
func (d *Decoder) Decode(data []byte) (*image.RGBA, error) {
	ok, err := d.decode(data)
	if !ok {
		return nil, err
	}
	defer avutil.FrameUnref(d.frame)
	return d.picture()
}

// decode leaves the picture in the decoder's frame.
func (d *Decoder) decode(data []byte) (bool, error) {
	if err := d.feed.send(d.codec, data); err != nil {
		avcodec.FlushBuffers(d.codec)
		return false, err
	}
	if err := avcodec.ReceiveFrame(d.codec, d.frame); err != nil {
		if avutil.IsAgain(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// vector is the room a picture has after its last row, as FFmpeg writes whole vectors.
const vector = 64

func (d *Decoder) picture() (*image.RGBA, error) {
	from := shapeOf(d.frame)
	if err := d.scaler.prepare(from, shape{from.width, from.height, avutil.PixelFormatRGBA}); err != nil {
		return nil, err
	}
	n := 4 * from.width * from.height
	out := &image.RGBA{Pix: make([]byte, n+vector)[:n], Stride: 4 * from.width, Rect: image.Rect(0, 0, from.width, from.height)}
	planes, strides := avutil.GetFrameData(d.frame), avutil.GetFrameLinesize(d.frame)
	pixels, stride := [8]unsafe.Pointer{unsafe.Pointer(&out.Pix[0])}, [8]int32{int32(out.Stride)}
	rows := swscale.Scale(d.scaler.ctx, &planes, &strides, 0, int32(from.height), &pixels, &stride)
	runtime.KeepAlive(out)
	if int(rows) != from.height {
		return nil, fmt.Errorf("FFmpeg converted %d rows of %d", rows, from.height)
	}
	return out, nil
}
