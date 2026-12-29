// Package capture reads a webcam's JPEGs as the camera compressed them.
package capture

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/bstkhq/go-ffmpeg-ffi/avcodec"
	"github.com/bstkhq/go-ffmpeg-ffi/avdevice"
	"github.com/bstkhq/go-ffmpeg-ffi/avformat"
	"github.com/bstkhq/go-ffmpeg-ffi/avutil"

	"github.com/bstkhq/go-camcast/internal/jpegs"
)

const (
	// recording starts the name of a file of consecutive JPEGs, which plays in a loop.
	recording = "file:"
	// moving is a test picture that moves, for whoever has no camera.
	moving = "test:"
)

const (
	// longest is the most pixels a side of a JPEG has.
	longest = 65535
	// fastest is far over what cameras give.
	fastest = 1000
	// The test picture is drawn and compressed here, and a whole round of it is kept.
	longestMoving = 3840
	fastestMoving = 120
)

// silence is how long a camera may give nothing before it is opened again.
const silence = 5 * time.Second

// Source is a camera and the mode it is opened in.
type Source struct {
	Device        string
	Width, Height int
	FPS           int
}

// Check refuses a source that cannot work, whatever is connected to the computer.
func (s Source) Check() error {
	if s.Device == "" || s.Device == recording {
		return errors.New("no device, or a recording without its path")
	}
	side, rate := longest, fastest
	if s.Device == moving {
		side, rate = longestMoving, fastestMoving
	}
	if min(s.Width, s.Height, s.FPS) <= 0 || max(s.Width, s.Height) > side || s.FPS > rate {
		return fmt.Errorf("%q cannot give %v, want up to %d pixels a side and %d fps", s.Device, s, side, rate)
	}
	return nil
}

// Run opens the camera and gives send each JPEG with the time it was captured, until ctx
// ends or the camera fails. The JPEG is send's to keep.
func (s Source) Run(ctx context.Context, send func(jpeg []byte, captured time.Time)) error {
	if err := s.Check(); err != nil {
		return err
	}
	if path, ok := strings.CutPrefix(s.Device, recording); ok {
		return s.playFile(ctx, path, send)
	}
	if s.Device == moving {
		pictures, err := pattern(ctx, s.Width, s.Height, s.FPS)
		if err != nil {
			return err
		}
		return s.play(ctx, pictures, send)
	}
	if err := s.webcam(ctx, send); err != nil {
		return fmt.Errorf("camera %q: %w", s.Device, err)
	}
	return nil
}

// String is the mode, as 1920x1080 at 30 fps.
func (s Source) String() string {
	return fmt.Sprintf("%dx%d at %d fps", s.Width, s.Height, s.FPS)
}

func (s Source) webcam(ctx context.Context, send func([]byte, time.Time)) error {
	if err := avdevice.RegisterAll(); err != nil {
		return err
	}
	format, device, options := s.input(runtime.GOOS)
	return s.film(ctx, format, device, options, send)
}

// film reads a device that FFmpeg opens in one of its input formats.
func (s Source) film(ctx context.Context, format, device string, options map[string]string, send func([]byte, time.Time)) error {
	// DirectShow opens and releases COM objects on the same thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	in, err := open(format, device, options)
	if err != nil {
		return fmt.Errorf("it is not there, is in use or gives no JPEG of %v: %w", s, err)
	}
	defer avformat.CloseInput(&in)
	if err := s.check(avformat.GetStream(in, 0)); err != nil {
		return err
	}
	return read(ctx, in, send)
}

// check refuses a camera that opened in another mode, as a driver may do without a word.
//
// DirectShow takes the first mode with the size and rate it is asked for, and go-ffmpeg-ffi
// cannot ask it for JPEG. A camera that gives raw video at the same ones may end here.
func (s Source) check(stream avformat.Stream) error {
	params := avformat.GetStreamCodecPar(stream)
	if avformat.GetCodecParCodecID(params) != avcodec.CodecIDMJPEG {
		return fmt.Errorf("it opened without JPEG at %v", s)
	}
	frames, seconds := avformat.GetStreamAvgFrameRate(stream)
	return s.accept(int(avformat.GetCodecParWidth(params)), int(avformat.GetCodecParHeight(params)), int(frames), int(seconds))
}

// accept compares the mode with the one a camera opened in. FFmpeg gives zeros for what it
// does not know.
func (s Source) accept(width, height, frames, seconds int) error {
	if (width != 0 || height != 0) && (width != s.Width || height != s.Height) {
		return fmt.Errorf("it gives %dx%d, and not %v", width, height, s)
	}
	if frames == 0 || seconds == 0 {
		return nil
	}
	// Many cameras give 29.97 for 30. One that gives 29 is in another mode.
	if fps, want := float64(frames)/float64(seconds), float64(s.FPS); math.Abs(fps-want) > want/100 {
		return fmt.Errorf("it gives %.4g fps, and not %v", fps, s)
	}
	return nil
}

func open(name, device string, options map[string]string) (avformat.FormatContext, error) {
	format := avformat.FindInputFormat(name)
	if format == nil {
		return nil, fmt.Errorf("FFmpeg has no %s input", name)
	}
	var opts avutil.Dictionary
	defer avutil.DictFree(&opts)
	for key, value := range options {
		if err := avutil.DictSet(&opts, key, value, 0); err != nil {
			return nil, err
		}
	}
	in := avformat.AllocContext()
	if in == nil {
		return nil, errors.New("FFmpeg has no memory for the camera")
	}
	// Set before open, so that V4L2 opens the device in nonblocking mode.
	avformat.AddFlags(in, avformat.AVFMT_FLAG_NONBLOCK)
	if err := avformat.OpenInput(&in, device, format, &opts); err != nil {
		return nil, err
	}
	return in, nil
}

// input is what FFmpeg opens on the platform.
func (s Source) input(platform string) (format, device string, options map[string]string) {
	options = map[string]string{
		"video_size": fmt.Sprintf("%dx%d", s.Width, s.Height),
		"framerate":  strconv.Itoa(s.FPS),
	}
	if platform == "windows" {
		return "dshow", "video=" + s.Device, options
	}
	options["input_format"] = "mjpeg"
	options["timestamps"] = "abs"
	return "v4l2", s.Device, options
}

func read(ctx context.Context, in avformat.FormatContext, send func([]byte, time.Time)) error {
	packet := avcodec.PacketAlloc()
	if packet == nil {
		return errors.New("FFmpeg has no memory for the camera")
	}
	defer avcodec.PacketFree(&packet)
	for ctx.Err() == nil {
		err := await(ctx, silence, func() error { return avformat.ReadFrame(in, packet) })
		if err != nil {
			return err
		}
		data := unsafe.Slice((*byte)(avcodec.GetPacketData(packet)), avcodec.GetPacketSize(packet))
		send(bytes.Clone(data), moment(time.Now(), avcodec.GetPacketPTS(packet)))
		avcodec.PacketUnref(packet)
	}
	return ctx.Err()
}

// await reads until there is something, for at most limit.
func await(ctx context.Context, limit time.Duration, read func() error) error {
	ctx, cancel := context.WithTimeoutCause(ctx, limit, errors.New("the camera stopped giving pictures"))
	defer cancel()
	for {
		if err := read(); !avutil.IsAgain(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(time.Millisecond):
		}
	}
}

// moment is when a picture was captured. V4L2 says when the kernel had it, in microseconds
// of the wall clock. A driver with a clock of its own, as one that counts from when the
// computer started, is years away from now, and its pictures get the time of reading.
func moment(now time.Time, pts int64) time.Time {
	if at := time.UnixMicro(pts); at.Before(now) && now.Sub(at) < time.Hour {
		return at
	}
	return now
}

func (s Source) playFile(ctx context.Context, path string, send func([]byte, time.Time)) error {
	data, err := readFile(path)
	if err != nil {
		return err
	}
	pictures, err := jpegs.Split(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if len(pictures) == 0 {
		return fmt.Errorf("no JPEG in %s", path)
	}
	return s.play(ctx, pictures, send)
}

// readFile reads a regular file. Another kind, as a pipe, may never end or never begin.
func readFile(path string) ([]byte, error) {
	// Without O_NONBLOCK, a pipe opens only when someone writes to it.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.Join(err, fmt.Errorf("%s is not a regular file", path))
	}
	return io.ReadAll(f)
}

// play gives the pictures in a loop, as a camera would.
func (s Source) play(ctx context.Context, pictures [][]byte, send func([]byte, time.Time)) error {
	clock := time.NewTicker(time.Second / time.Duration(s.FPS))
	defer clock.Stop()
	for i := 0; ; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-clock.C:
			send(bytes.Clone(pictures[i%len(pictures)]), time.Now())
		}
	}
}
