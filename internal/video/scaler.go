package video

import (
	"fmt"

	"github.com/bstkhq/go-ffmpeg-ffi/avutil"
	"github.com/bstkhq/go-ffmpeg-ffi/swscale"
)

// shape is the size and pixels of a frame.
type shape struct {
	width, height int
	format        avutil.PixelFormat
}

func shapeOf(frame avutil.Frame) shape {
	return shape{int(avutil.GetFrameWidth(frame)), int(avutil.GetFrameHeight(frame)), avutil.PixelFormat(avutil.GetFrameFormat(frame))}
}

// scaler keeps what one conversion needs until another comes.
type scaler struct {
	ctx      swscale.Context
	from, to shape
}

func (s *scaler) prepare(from, to shape) error {
	if s.ctx != nil && from == s.from && to == s.to {
		return nil
	}
	s.close()
	s.from, s.to = from, to
	flags := int32(swscale.FlagPoint)
	if from.width != to.width || from.height != to.height {
		flags = swscale.FlagBilinear
	}
	s.ctx = swscale.GetContext(from.width, from.height, from.format, to.width, to.height, to.format, flags, nil, nil, nil)
	if s.ctx == nil {
		return fmt.Errorf("FFmpeg cannot convert %+v into %+v", from, to)
	}
	return nil
}

func (s *scaler) close() {
	swscale.FreeContext(s.ctx)
	s.ctx = nil
}
