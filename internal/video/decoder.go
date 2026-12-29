package video

import (
	"fmt"
	"image"
	"maps"
	"runtime"
	"time"
	"unsafe"

	"github.com/bstkhq/go-ffmpeg-ffi/avcodec"
	"github.com/bstkhq/go-ffmpeg-ffi/avutil"
	"github.com/bstkhq/go-ffmpeg-ffi/swscale"
)

// Decoder turns compressed pictures into Go's, for one goroutine at a time.
type Decoder struct {
	codec  avcodec.Context
	feed   *feed
	frame  avutil.Frame // The picture that came out.
	spare  avutil.Frame // For the next one.
	scaler scaler
	count  int64
	held   map[int64]time.Time // When the good pictures that have not come out were captured.
	never  int                 // How many of them never will.
}

// reordered is more pictures than a decoder may hold to put them in order.
const reordered = 32

// NewDecoder opens a decoder. It fails where FFmpeg's libraries are missing.
func NewDecoder(codec Codec) (*Decoder, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	d := &Decoder{held: map[int64]time.Time{}}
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
	// By default FFmpeg gives a picture cut in its middle as good.
	options := map[string]string{"err_detect": "explode"}
	switch codec {
	case H264:
		// With more threads it says nothing of a slice that is cut.
		options["threads"], options["flags"] = "1", "low_delay"
	case H265:
		// Slices keep no picture back, as threads by picture would.
		options["threads"], options["thread_type"], options["flags"] = "4", "slice", "low_delay"
	}
	var err error
	if d.codec, err = open(found, func(avcodec.Context) {}, options); err != nil {
		return err
	}
	if d.frame, d.spare = avutil.FrameAlloc(), avutil.FrameAlloc(); d.frame == nil || d.spare == nil {
		return errMemory
	}
	d.feed, err = newFeed()
	return err
}

// Close releases what the decoder holds. The pictures it gave stay valid.
func (d *Decoder) Close() {
	d.scaler.close()
	avutil.FrameFree(&d.frame)
	avutil.FrameFree(&d.spare)
	if d.feed != nil {
		d.feed.close()
	}
	avcodec.FreeContext(&d.codec)
}

// Decode takes a picture, with the time it was captured, and gives the one that is ready with
// its own. It is that one at once, unless the stream has pictures out of order: with B-frames
// it is an older one, or none at first.
func (d *Decoder) Decode(data []byte, captured time.Time) (*image.RGBA, time.Time, error) {
	number, err := d.decode(data, captured)
	if number < 0 {
		return nil, time.Time{}, err
	}
	defer avutil.FrameUnref(d.frame)
	captured = d.held[number]
	delete(d.held, number)
	m, err := d.picture()
	return m, captured, err
}

// decode leaves the newest picture that is ready in the decoder's frame, and returns its
// number, or a negative one if there is none.
func (d *Decoder) decode(data []byte, captured time.Time) (number int64, err error) {
	sent := d.count
	d.count++
	if err := d.feed.send(d.codec, data, sent); err != nil {
		d.Flush()
		return -1, err
	}
	maps.DeleteFunc(d.held, func(held int64, _ time.Time) bool {
		old := held <= sent-reordered
		if old {
			d.never++
		}
		return old
	})
	d.held[sent] = captured
	for number = -1; ; {
		if err := avcodec.ReceiveFrame(d.codec, d.spare); err != nil {
			if avutil.IsAgain(err) {
				return number, nil
			}
			delete(d.held, sent) // The error counts it.
			d.Flush()
			return -1, err
		}
		// A broken picture of H.265 comes out with the next one, though it was refused.
		if ready := avutil.GetFramePTS(d.spare); d.holds(ready) {
			if number >= 0 { // A newer one takes its place.
				delete(d.held, number)
				d.never++
			}
			number, d.frame, d.spare = ready, d.spare, d.frame
		}
	}
}

// Flush forgets the good pictures that have not come out, which never will.
func (d *Decoder) Flush() {
	avcodec.FlushBuffers(d.codec)
	d.never += len(d.held)
	clear(d.held)
}

// Forget has the good pictures that have not come out never do so, and returns how many. Those
// that go in later may still need them.
func (d *Decoder) Forget() (pictures int) {
	pictures = len(d.held)
	clear(d.held)
	return pictures
}

// Dropped returns how many good pictures went in and will never come out, since it was asked
// the last time.
func (d *Decoder) Dropped() (pictures int) {
	pictures, d.never = d.never, 0
	return pictures
}

func (d *Decoder) holds(number int64) bool {
	_, ok := d.held[number]
	return ok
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
