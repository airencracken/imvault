// SPDX-License-Identifier: AGPL-3.0-or-later

package imaging

import (
	"bufio"
	"encoding/binary"
	"image"
	"io"

	"github.com/disintegration/imaging"
)

// orientation is the EXIF tag that says how a camera was held. Anything
// outside 1 to 8 means upright.
type orientation int

// jpegHeader is what matters about a JPEG before its pixels are decoded.
type jpegHeader struct {
	orientation orientation
	// baseline is what cameras write. A progressive file makes the decoder
	// hold every coefficient at once, about five times the memory.
	baseline bool
}

// readJPEGHeader walks the markers in front of the first scan. A file it
// cannot follow gets the zero value; the decoder reports real damage.
func readJPEGHeader(r io.Reader) jpegHeader {
	var header jpegHeader
	in := bufio.NewReaderSize(r, 64*1024)
	var soi [2]byte
	if _, err := io.ReadFull(in, soi[:]); err != nil || soi != [2]byte{0xff, 0xd8} {
		return header
	}
	for {
		marker, length, ok := nextSegment(in)
		if !ok {
			return header
		}
		if marker == 0xc0 || marker == 0xc1 {
			header.baseline = true
		}
		if marker != 0xe1 || header.orientation != 0 {
			if _, err := in.Discard(length); err != nil {
				return header
			}
			continue
		}
		segment := make([]byte, length)
		if _, err := io.ReadFull(in, segment); err != nil {
			return header
		}
		header.orientation = exifOrientation(segment)
	}
}

// nextSegment reads the next marker that carries data and the length of that
// data. It reports false at the first scan, the end, or anything malformed.
func nextSegment(in *bufio.Reader) (marker byte, length int, ok bool) {
	for {
		marker, ok = nextMarker(in)
		if !ok || marker == 0xda || marker == 0xd9 {
			return 0, 0, false
		}
		if marker != 0x01 && (marker < 0xd0 || marker > 0xd7) {
			break // the skipped ones have no length
		}
	}
	var size [2]byte
	if _, err := io.ReadFull(in, size[:]); err != nil {
		return 0, 0, false
	}
	length = int(binary.BigEndian.Uint16(size[:])) - 2
	return marker, length, length >= 0
}

func nextMarker(in *bufio.Reader) (byte, bool) {
	b, err := in.ReadByte()
	if err != nil || b != 0xff {
		return 0, false
	}
	for b == 0xff { // padding is allowed before a marker
		if b, err = in.ReadByte(); err != nil {
			return 0, false
		}
	}
	return b, b != 0
}

// exifOrientation reads tag 0x0112 from an APP1 segment, or returns 0.
func exifOrientation(segment []byte) orientation {
	if len(segment) < 14 || string(segment[:6]) != "Exif\x00\x00" {
		return 0
	}
	tiff := segment[6:]
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0
	}
	offset := uint64(order.Uint32(tiff[4:8]))
	if offset+2 > uint64(len(tiff)) {
		return 0
	}
	count := int(order.Uint16(tiff[offset:]))
	entries := tiff[offset+2:]
	for i := 0; i < count && len(entries) >= 12; i++ {
		if order.Uint16(entries) == 0x0112 {
			if value := orientation(order.Uint16(entries[8:])); value >= 1 && value <= 8 {
				return value
			}
			return 0
		}
		entries = entries[12:]
	}
	return 0
}

// upright turns img the way o says it was taken.
func (o orientation) upright(img image.Image) image.Image {
	switch o {
	case 2:
		return imaging.FlipH(img)
	case 3:
		return imaging.Rotate180(img)
	case 4:
		return imaging.FlipV(img)
	case 5:
		return imaging.Transpose(img)
	case 6:
		return imaging.Rotate270(img)
	case 7:
		return imaging.Transverse(img)
	case 8:
		return imaging.Rotate90(img)
	}
	return img
}

// sideways reports whether turning upright swaps width and height.
func (o orientation) sideways() bool { return o >= 5 && o <= 8 }

// turned is o followed by a quarter turn clockwise, so a correction needs one
// copy of the pixels rather than two.
func (o orientation) turned() orientation {
	switch o {
	case 2:
		return 7
	case 3:
		return 8
	case 4:
		return 5
	case 5:
		return 2
	case 6:
		return 3
	case 7:
		return 4
	case 8:
		return 1
	}
	return 6
}
