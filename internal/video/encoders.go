package video

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/bstkhq/go-ffmpeg-ffi/avcodec"
	"github.com/bstkhq/go-ffmpeg-ffi/avutil"
)

// Spec is how to compress a camera.
type Spec struct {
	Codec         Codec
	Width, Height int
	FPS           int
	Bitrate       int    // Bits a second.
	Encoder       string // One of FFmpeg's names or, for Probe, one of the words below.
}

func openEncoder(spec Spec) (avcodec.Context, error) {
	codec := avcodec.FindEncoderByName(spec.Encoder)
	if codec == nil {
		return nil, errors.New("not in this FFmpeg")
	}
	if avcodec.GetCodecID(codec) != ids[spec.Codec] {
		return nil, fmt.Errorf("not of %s", spec.Codec)
	}
	return open(codec, func(ctx avcodec.Context) {
		avcodec.SetCtxWidth(ctx, int32(spec.Width))
		avcodec.SetCtxHeight(ctx, int32(spec.Height))
		avcodec.SetCtxPixFmt(ctx, int32(pixels(spec.Encoder)))
		avcodec.SetCtxTimeBase(ctx, 1, int32(spec.FPS))
		avcodec.SetCtxFramerate(ctx, int32(spec.FPS), 1)
		avcodec.SetCtxBitRate(ctx, int64(spec.Bitrate))
		// A whole picture each second, so that whoever arrives soon sees something, and
		// none that waits for a later one.
		avcodec.SetCtxGopSize(ctx, int32(spec.FPS))
		avcodec.SetCtxMaxBFrames(ctx, 0)
	}, options(spec))
}

// The words an encoder's setting takes besides one of FFmpeg's names.
const (
	Auto = "auto" // The graphics card, or else the processor.
	GPU  = "gpu"
	CPU  = "cpu"
)

var cards = map[Codec][]string{
	H264: {"h264_nvenc", "h264_qsv", "h264_amf", "h264_mf"},
	H265: {"hevc_nvenc", "hevc_qsv", "hevc_amf", "hevc_mf"},
}

var processors = map[Codec][]string{
	H264: {"libx264", "libopenh264"},
	H265: {"libx265"},
}

// pixels is what an encoder takes. The graphics cards share NV12.
func pixels(encoder string) avutil.PixelFormat {
	if strings.HasPrefix(encoder, "lib") {
		return avutil.PixelFormatYUV420P
	}
	return avutil.PixelFormatNV12
}

func candidates(spec Spec) []string {
	switch spec.Encoder {
	case Auto, "":
		return append(append([]string{}, cards[spec.Codec]...), processors[spec.Codec]...)
	case GPU:
		return cards[spec.Codec]
	case CPU:
		return processors[spec.Codec]
	}
	return []string{spec.Encoder}
}

// options are the ones that keep each encoder from holding pictures back, and its bitrate
// even.
func options(spec Spec) map[string]string {
	rate := strconv.Itoa(spec.Bitrate)
	// Some encoders tell all they do, which the offset leaves out. Errors are still said.
	out := map[string]string{"maxrate": rate, "bufsize": rate, "log_level_offset": "16"}
	for key, value := range live[spec.Encoder] {
		out[key] = value
	}
	return out
}

var live = map[string]map[string]string{
	"libx264":    {"preset": "veryfast", "tune": "zerolatency", "threads": "4"},
	"libx265":    {"preset": "ultrafast", "tune": "zerolatency", "x265-params": "repeat-headers=1:log-level=error"},
	"h264_nvenc": {"preset": "p1", "tune": "ull", "delay": "0", "zerolatency": "1"},
	"hevc_nvenc": {"preset": "p1", "tune": "ull", "delay": "0", "zerolatency": "1"},
	"h264_qsv":   {"preset": "veryfast", "async_depth": "1"},
	"hevc_qsv":   {"preset": "veryfast", "async_depth": "1"},
	"h264_amf":   {"usage": "ultralowlatency"},
	"hevc_amf":   {"usage": "ultralowlatency"},
	// Without hw_encoding, Media Foundation would use the processor.
	"h264_mf": {"scenario": "live_streaming", "hw_encoding": "1"},
	"hevc_mf": {"scenario": "live_streaming", "hw_encoding": "1"},
}
