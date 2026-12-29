// Package jpegrtp prepares a camera's JPEG for RTP. RFC 2435 sends the size, the
// quantization tables and the scan alone, and a receiver supposes all the rest, so a JPEG
// that does not go with what it supposes cannot travel.
package jpegrtp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/bstkhq/go-camcast/internal/jpegs"
)

// maxSide is the longest side RFC 2435 can say, in pixels.
const maxSide = 2040

var errNoSize = errors.New("JPEG without a size")

// Strip returns the JPEG with only the segments an RTP packetiser needs: a camera's own
// ones, as the APP15 of some webcams, make gortsplib lose its place. The pixels stay
// as the camera compressed them. It fails, and says why, if RTP cannot carry the JPEG.
func Strip(jpeg []byte) ([]byte, error) {
	if !bytes.HasPrefix(jpeg, jpegs.Start) {
		return nil, errors.New("not a JPEG")
	}
	out := append(make([]byte, 0, len(jpeg)+2), jpegs.Start...)
	var frame []byte
	for rest := jpeg[len(jpegs.Start):]; ; {
		segment, after, err := jpegs.Next(rest)
		if err != nil {
			return nil, err
		}
		if segment[1] == jpegs.SOF0 {
			frame = segment[4:]
		}
		keep, err := check(segment[1], segment[min(4, len(segment)):], frame)
		if err != nil {
			return nil, err
		}
		if keep {
			out = append(out, segment...)
		}
		if rest = after; segment[1] == jpegs.SOS {
			return finish(out, rest)
		}
	}
}

// finish adds the scan and the end of the image. Some cameras write more after it, or no end.
func finish(out, rest []byte) ([]byte, error) {
	scan, _ := jpegs.Scan(rest)
	if len(scan) == 0 {
		return nil, jpegs.ErrBroken
	}
	return append(append(out, scan...), 0xff, jpegs.EOI), nil
}

// check reports whether the packetiser needs a segment. Frame is the body of the start of
// frame, once it has come.
func check(marker byte, body, frame []byte) (keep bool, err error) {
	switch {
	case marker == jpegs.DHT:
		return false, checkHuffman(body)
	case marker == jpegs.SOF0:
		return true, checkFrame(body)
	case marker == jpegs.SOS:
		return true, checkScan(body, frame)
	case marker > jpegs.SOF0 && marker <= 0xcf:
		return false, errors.New("RTP carries only baseline JPEG")
	case marker == jpegs.DRI:
		return checkInterval(body)
	}
	return marker == jpegs.DQT, nil
}

func checkFrame(body []byte) error {
	if len(body) != 15 || body[0] != 8 || body[5] != 3 {
		return errors.New("RTP carries only JPEG of three components and 8 bits")
	}
	if err := CheckSize(int(binary.BigEndian.Uint16(body[3:])), int(binary.BigEndian.Uint16(body[1:]))); err != nil {
		return err
	}
	// How many samples each component has, in nibbles across and down.
	sampling := [3]byte{body[7], body[10], body[13]}
	if sampling != [3]byte{0x22, 0x11, 0x11} && sampling != [3]byte{0x21, 0x11, 0x11} {
		return errors.New("RTP carries only JPEG in 4:2:0 or 4:2:2")
	}
	return nil
}

// CheckSize refuses the sizes that RTP cannot carry a JPEG of.
func CheckSize(width, height int) error {
	if width <= 0 || height <= 0 {
		return errNoSize
	}
	if width > maxSide || height > maxSide {
		return fmt.Errorf("JPEG of %dx%d, and RTP carries up to %d a side", width, height, maxSide)
	}
	if width%8 != 0 || height%8 != 0 {
		return fmt.Errorf("JPEG of %dx%d, and RTP carries only multiples of 8", width, height)
	}
	return nil
}

// checkScan wants the three components in the frame's order, the first with the Huffman
// tables 0 and the others with 1, as a receiver supposes.
func checkScan(body, frame []byte) error {
	if frame == nil {
		return errNoSize
	}
	if !bytes.Equal(body, []byte{3, frame[6], 0x00, frame[9], 0x11, frame[12], 0x11, 0, 63, 0}) {
		return errors.New("RTP carries only JPEG with one scan and the usual tables for each component")
	}
	return nil
}

func checkInterval(body []byte) (keep bool, err error) {
	if len(body) != 2 {
		return false, jpegs.ErrBroken
	}
	// An interval of zero says there are none, and the packetiser refuses it.
	return binary.BigEndian.Uint16(body) != 0, nil
}

func checkHuffman(body []byte) error {
	for len(body) > 0 {
		size := 17
		if len(body) < size {
			return jpegs.ErrBroken
		}
		for _, count := range body[1:17] {
			size += int(count)
		}
		if size > len(body) {
			return jpegs.ErrBroken
		}
		if !bytes.Equal(body[1:size], standard[body[0]]) {
			return errors.New("JPEG with its own Huffman tables, which RTP cannot carry")
		}
		body = body[size:]
	}
	return nil
}
