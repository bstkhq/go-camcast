// Package jpegs finds its way through JPEGs without decompressing them.
package jpegs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// The markers that say what a segment is.
const (
	SOF0 = 0xc0 // Start of a baseline frame.
	DHT  = 0xc4 // Huffman tables.
	RST0 = 0xd0 // The first of eight restarts, which are inside a scan.
	RST7 = 0xd7
	SOI  = 0xd8 // Start of the image.
	EOI  = 0xd9 // End of the image.
	SOS  = 0xda // Start of a scan, which comes right after its segment.
	DQT  = 0xdb // Quantization tables.
	DRI  = 0xdd // Restart interval.
)

// Start is how each JPEG starts.
var Start = []byte{0xff, SOI}

// ErrBroken is for data with no segment where there should be one.
var ErrBroken = errors.New("JPEG cut or broken")

// Next returns the segment that data starts with, from its marker on, and what comes after.
// It skips the bytes 0xff that may fill the room before a marker.
func Next(data []byte) (segment, rest []byte, err error) {
	for bytes.HasPrefix(data, []byte{0xff, 0xff}) {
		data = data[1:]
	}
	size := length(data)
	if size == 0 || size > len(data) {
		return nil, nil, ErrBroken
	}
	return data[:size], data[size:], nil
}

// length is the size of the segment that data starts with, or zero if there is none.
func length(data []byte) int {
	if len(data) < 2 || data[0] != 0xff || data[1] == 0 {
		return 0
	}
	if data[1] >= RST0 && data[1] <= EOI {
		return 2 // These markers have nothing with them.
	}
	if len(data) < 4 {
		return 0
	}
	body := int(binary.BigEndian.Uint16(data[2:]))
	if body < 2 {
		return 0
	}
	return 2 + body
}

// Scan cuts data, which starts right after a scan's segment, where the next segment starts.
func Scan(data []byte) (scan, rest []byte) {
	for from := 0; ; {
		i := bytes.IndexByte(data[from:], 0xff)
		if i < 0 || from+i+1 == len(data) {
			return data, nil
		}
		from += i + 1
		if next := data[from]; next != 0 && next != 0xff && (next < RST0 || next > RST7) {
			return data[:from-1], data[from-1:]
		}
	}
}

// Split cuts consecutive JPEGs. There may be zeros between them, as some cameras write.
func Split(data []byte) ([][]byte, error) {
	var out [][]byte
	for ; len(data) > 0; data = bytes.TrimLeft(data, "\x00") {
		n, err := size(data)
		if err != nil {
			return nil, fmt.Errorf("picture %d: %w", len(out)+1, err)
		}
		out = append(out, data[:n:n])
		data = data[n:]
	}
	return out, nil
}

// size is how many bytes the first JPEG of data takes.
func size(data []byte) (int, error) {
	if !bytes.HasPrefix(data, Start) {
		return 0, errors.New("not a JPEG")
	}
	var scan []byte
	for rest := data[len(Start):]; ; {
		segment, after, err := Next(rest)
		if err != nil {
			return 0, err
		}
		rest = after
		switch marker := segment[1]; {
		case marker == SOS:
			scan, rest = Scan(rest)
		case marker == SOI || marker == EOI && len(scan) == 0:
			return 0, ErrBroken // Another JPEG starts, or this one has no picture.
		case marker == EOI:
			return len(data) - len(rest), nil
		}
	}
}
