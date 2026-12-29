// Package video compresses and decompresses pictures in memory with FFmpeg.
package video

import (
	"errors"
	"sync"

	"github.com/bstkhq/go-ffmpeg-ffi"
	"github.com/bstkhq/go-ffmpeg-ffi/avcodec"
	"github.com/bstkhq/go-ffmpeg-ffi/avutil"
)

// Codec is a way to compress pictures.
type Codec string

// The codecs a camera travels in.
const (
	JPEG Codec = "jpeg"
	H264 Codec = "h264"
	H265 Codec = "h265"
)

var ids = map[Codec]avcodec.CodecID{JPEG: avcodec.CodecIDMJPEG, H264: avcodec.CodecIDH264, H265: avcodec.CodecIDHEVC}

var errMemory = errors.New("FFmpeg has no memory")

// Load loads FFmpeg's libraries once.
var Load = sync.OnceValue(ffmpeg.Init)

// open opens a codec with its options, after prepare sets what is not one.
func open(codec avcodec.Codec, prepare func(avcodec.Context), options map[string]string) (avcodec.Context, error) {
	ctx := avcodec.AllocContext3(codec)
	if ctx == nil {
		return nil, errMemory
	}
	prepare(ctx)
	var opts avutil.Dictionary
	defer avutil.DictFree(&opts)
	for key, value := range options {
		if err := avutil.DictSet(&opts, key, value, 0); err != nil {
			avcodec.FreeContext(&ctx)
			return nil, err
		}
	}
	if err := avcodec.Open2(ctx, codec, &opts); err != nil {
		avcodec.FreeContext(&ctx)
		return nil, err
	}
	return ctx, nil
}
