package server

import (
	"errors"
	"fmt"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"github.com/bstkhq/go-camcast/internal/video"
)

func (c *channel) spec() video.Spec {
	return video.Spec{
		Codec: video.Codec(c.config.Format), Width: c.config.Size.Width, Height: c.config.Size.Height,
		FPS: c.config.FPS, Bitrate: int(c.config.Bitrate), Encoder: c.config.Encoder,
	}
}

func (c *channel) compressed() bool { return c.config.Format != string(video.JPEG) }

// format is the channel's, still without the parameters that depend on the encoder.
func (c *channel) format() format.Format {
	switch video.Codec(c.config.Format) {
	case video.H264:
		return &format.H264{PayloadTyp: 96, PacketizationMode: 1}
	case video.H265:
		return &format.H265{PayloadTyp: 96}
	}
	return &format.MJPEG{}
}

// choose finds the encoder, and tells its parameters in the channel's format. It is used until
// it fails.
func (c *channel) choose() error {
	encoder, units, err := video.Probe(c.spec())
	if err != nil {
		return err
	}
	c.encoder = encoder
	c.log.Info("encoder found", "encoder", encoder)
	kinds := map[byte][]byte{}
	switch f := c.media.Formats[0].(type) {
	case *format.H264:
		for _, unit := range units {
			kinds[unit[0]&31] = unit
		}
		f.SPS, f.PPS = kinds[7], kinds[8]
	case *format.H265:
		for _, unit := range units {
			kinds[unit[0]>>1&63] = unit
		}
		f.VPS, f.SPS, f.PPS = kinds[32], kinds[33], kinds[34]
	}
	return nil
}

// transcoder opens the encoder that worked, or finds another if it does not any more, as a
// graphics card that is busy now.
func (c *channel) transcoder(to stream) (*video.Transcoder, error) {
	spec := c.spec()
	if spec.Encoder = c.encoder; c.encoder != "" {
		if t, err := video.NewTranscoder(spec); err == nil {
			return t, nil
		}
	}
	if err := c.choose(); err != nil {
		return nil, err
	}
	to.ReloadDesc()
	spec.Encoder = c.encoder
	return video.NewTranscoder(spec)
}

// compressor sends the camera's pictures compressed again.
type compressor struct {
	*video.Transcoder
	packetise func(units [][]byte) ([]*rtp.Packet, error)
	whole     func(units [][]byte) bool
	skip      func(error)
	done      func()
}

func (c *channel) compressor(to stream, packetise func([][]byte) ([]*rtp.Packet, error), whole func([][]byte) bool) (packer, error) {
	t, err := c.transcoder(to)
	if err != nil {
		return nil, err
	}
	c.log.Info("compressing", "encoder", c.encoder)
	return &compressor{Transcoder: t, packetise: packetise, whole: whole, skip: c.skipper(), done: func() { c.log.Info("compressing no more") }}, nil
}

func (c *compressor) close() {
	c.Close()
	c.done()
}

func (c *compressor) pack(f Frame) ([]parcel, error) {
	pictures, err := c.Transcode(f.JPEG, f.Captured)
	if errors.Is(err, video.ErrPicture) {
		c.skip(err)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []parcel
	for _, p := range pictures {
		packets, err := c.packetise(p.Units)
		if err != nil {
			return nil, fmt.Errorf("packets: %w", err)
		}
		out = append(out, parcel{packets, p.Captured, c.whole(p.Units)})
	}
	return out, nil
}
