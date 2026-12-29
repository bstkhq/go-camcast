package video

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/bstkhq/go-ffmpeg-ffi"
	"github.com/bstkhq/go-ffmpeg-ffi/avcodec"
	"github.com/bstkhq/go-ffmpeg-ffi/avformat"
)

// feed puts bytes that Go holds in FFmpeg's packets, for which go-ffmpeg-ffi has no
// function. FFmpeg reads them as the parts of a multipart stream, each with its length
// before it, so none waits for the next. The stream is made for JPEGs, but FFmpeg does not
// look inside a part, which serves for any codec.
type feed struct {
	parts  bytes.Buffer
	source *ffmpeg.CustomIOContext
	stream avformat.FormatContext
	packet avcodec.Packet
}

func newFeed() (*feed, error) {
	f := &feed{packet: avcodec.PacketAlloc()}
	if err := f.open(); err != nil {
		f.close()
		return nil, err
	}
	return f, nil
}

func (f *feed) open() error {
	if f.packet == nil {
		return errMemory
	}
	format := avformat.FindInputFormat("mpjpeg")
	if format == nil {
		return errors.New("FFmpeg cannot read a multipart stream")
	}
	var err error
	if f.source, err = ffmpeg.NewCustomIOContext(&ffmpeg.IOCallbacks{Read: f.parts.Read}, false); err != nil {
		return err
	}
	if f.stream = avformat.AllocContext(); f.stream == nil {
		return errMemory
	}
	avformat.SetIOContext(f.stream, f.source.AVIOContext())
	// It opens on the head of a first part, whose bytes nobody decodes.
	f.write([]byte{0})
	if err := avformat.OpenInput(&f.stream, "", format, nil); err != nil {
		return err
	}
	defer avcodec.PacketUnref(f.packet)
	return avformat.ReadFrame(f.stream, f.packet)
}

func (f *feed) close() {
	avcodec.PacketFree(&f.packet)
	avformat.CloseInput(&f.stream)
	if f.source != nil {
		_ = f.source.Close()
	}
}

func (f *feed) write(data []byte) {
	fmt.Fprintf(&f.parts, "\r\n--part\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(data))
	f.parts.Write(data)
}

// send gives the bytes of one picture to a decoder, and the number that its frame will have.
func (f *feed) send(ctx avcodec.Context, data []byte, number int64) error {
	if len(data) == 0 {
		return errors.New("empty picture")
	}
	f.write(data)
	if err := avformat.ReadFrame(f.stream, f.packet); err != nil {
		return err
	}
	defer avcodec.PacketUnref(f.packet)
	if got := int(avcodec.GetPacketSize(f.packet)); got != len(data) {
		return fmt.Errorf("FFmpeg read %d bytes of a picture of %d", got, len(data))
	}
	avcodec.SetPacketPTS(f.packet, number)
	return avcodec.SendPacket(ctx, f.packet)
}
