// SPDX-License-Identifier: AGPL-3.0-or-later

// Package imaging decodes uploaded pictures and derives the thumbnail and
// preview renditions stored alongside them.
package imaging

import (
	"bufio"
	"bytes"
	"fmt"
	"image"
	"io"

	"github.com/disintegration/imaging"

	// Register additional decoders with the standard image package.
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// The limits guard against decompression bombs. One full-resolution decode
// runs at a time by default.
const (
	// MaxPixels holds for every format. It has room for the 5712x4284 photos
	// that phones call 24 megapixels.
	MaxPixels = 25_000_000
	// MaxPhotoPixels holds for baseline JPEG, which cameras write and which
	// decodes in as little as a third of the memory. It has room for the
	// 8160x6144 photos that phones call 50 megapixels.
	MaxPhotoPixels = 51_000_000
)

// CheckDimensions refuses an image before any of its pixels are allocated. It
// or checkPhoto has to come before every decoder that can be handed an upload.
func CheckDimensions(width, height int) error {
	return checkPixels(width, height, MaxPixels)
}

func checkPixels(width, height, limit int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("image has invalid dimensions %dx%d", width, height)
	}
	// Each side is bounded first so the product cannot overflow.
	if width > limit || height > limit || int64(width)*int64(height) > int64(limit) {
		return fmt.Errorf("too large to process: %dx%d is over %d megapixels", width, height, limit/1_000_000)
	}
	return nil
}

// checkPhoto reads what is needed to decode a still image safely: its format,
// and for a JPEG how the camera was held.
func checkPhoto(rs io.ReadSeeker) (format string, held orientation, err error) {
	if err := rewind(rs); err != nil {
		return "", 0, err
	}
	config, format, err := image.DecodeConfig(bufio.NewReaderSize(rs, 64*1024))
	if err != nil {
		return "", 0, fmt.Errorf("unsupported or corrupt image: %w", err)
	}
	limit := MaxPixels
	if format == "jpeg" {
		if err := rewind(rs); err != nil {
			return "", 0, err
		}
		header := readJPEGHeader(rs)
		held = header.orientation
		if header.baseline {
			limit = MaxPhotoPixels
		}
	}
	if err := checkPixels(config.Width, config.Height, limit); err != nil {
		return "", 0, err
	}
	return format, held, rewind(rs)
}

// Rendition is an encoded derivative image.
type Rendition struct {
	Data []byte
	Ext  string
	Mime string
}

// Result describes a successfully processed upload.
type Result struct {
	Width   int
	Height  int
	Mime    string
	Ext     string
	Thumb   Rendition
	Preview Rendition
}

// Options controls rendition generation.
type Options struct {
	ThumbMax    int
	PreviewMax  int
	JPEGQuality int
}

// maxEncodedBytes bounds how much input Process will buffer when the caller
// cannot supply a seekable reader. Callers are expected to enforce their own
// upload limits; this is a backstop.
const maxEncodedBytes = 128 << 20

// Process decodes an image from r and builds the thumbnail and preview.
//
// Orientation metadata is honored so that phone photos are not shown
// sideways. Animated inputs are flattened to their first frame.
//
// r is read twice (once to inspect the header, once to decode), so a seekable
// reader is preferred; anything else is buffered in memory.
func Process(r io.Reader, opts Options) (*Result, error) {
	rs, err := asReadSeeker(r)
	if err != nil {
		return nil, err
	}

	// Pass 1: header only, so we can reject bombs before allocating pixels.
	format, held, err := checkPhoto(rs)
	if err != nil {
		return nil, err
	}

	mime, ext, err := describe(format)
	if err != nil {
		return nil, err
	}

	// Pass 2: full decode. Only the small copies are turned upright, since
	// turning the full image would need four more bytes for every pixel.
	src, _, err := image.Decode(rs)
	if err != nil {
		return nil, fmt.Errorf("decode image: %w", err)
	}

	transparent := hasTransparency(src)
	bounds := src.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if held.sideways() {
		width, height = height, width
	}

	thumb, err := render(src, opts.ThumbMax, opts.JPEGQuality, transparent, held)
	if err != nil {
		return nil, fmt.Errorf("render thumbnail: %w", err)
	}
	preview, err := render(src, opts.PreviewMax, opts.JPEGQuality, transparent, held)
	if err != nil {
		return nil, fmt.Errorf("render preview: %w", err)
	}

	return &Result{
		Width:   width,
		Height:  height,
		Mime:    mime,
		Ext:     ext,
		Thumb:   thumb,
		Preview: preview,
	}, nil
}

// asReadSeeker returns a rewindable view of r, buffering in memory when r is
// not already seekable.
func asReadSeeker(r io.Reader) (io.ReadSeeker, error) {
	if rs, ok := r.(io.ReadSeeker); ok {
		return rs, nil
	}

	data, err := io.ReadAll(io.LimitReader(r, maxEncodedBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read image: %w", err)
	}
	if len(data) > maxEncodedBytes {
		return nil, fmt.Errorf("image exceeds the %d MiB processing limit", maxEncodedBytes>>20)
	}
	return bytes.NewReader(data), nil
}

// rewind returns a seekable reader to its start.
func rewind(rs io.ReadSeeker) error {
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind image: %w", err)
	}
	return nil
}

// Render produces an encoded rendition of img fitted within max on its longest
// edge. Transparency is preserved by encoding to PNG when the image has any
// non-opaque pixel, and to JPEG otherwise.
//
// It is exported so the media pipeline can reuse it for frames extracted from
// animations and clips.
func Render(img image.Image, max, quality int) (Rendition, error) {
	return render(img, max, quality, hasTransparency(img), 0)
}

// render scales img to fit within max on its longest edge. Images already
// smaller than max are kept at their original size. The result is upright.
func render(img image.Image, max, quality int, transparent bool, held orientation) (Rendition, error) {
	if max <= 0 {
		max = 480
	}
	scaled := held.upright(imaging.Fit(img, max, max, imaging.Lanczos))

	var buf bytes.Buffer
	if transparent {
		if err := imaging.Encode(&buf, scaled, imaging.PNG); err != nil {
			return Rendition{}, err
		}
		return Rendition{Data: buf.Bytes(), Ext: "png", Mime: "image/png"}, nil
	}

	if err := imaging.Encode(&buf, scaled, imaging.JPEG, imaging.JPEGQuality(quality)); err != nil {
		return Rendition{}, err
	}
	return Rendition{Data: buf.Bytes(), Ext: "jpg", Mime: "image/jpeg"}, nil
}

// hasTransparency reports whether the image contains any pixel that is not
// fully opaque. Sampling keeps this cheap for large photos.
func hasTransparency(img image.Image) bool {
	b := img.Bounds()
	if b.Empty() {
		return false
	}

	// Cheap path: formats that cannot express alpha at all.
	switch img.(type) {
	case *image.YCbCr, *image.Gray, *image.Gray16:
		return false
	}

	step := 1
	const samples = 200_000
	if area := b.Dx() * b.Dy(); area > samples {
		step = area/samples + 1
	}

	i := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if i%step == 0 {
				if _, _, _, a := img.At(x, y).RGBA(); a != 0xffff {
					return true
				}
			}
			i++
		}
	}
	return false
}

func describe(format string) (mime, ext string, err error) {
	switch format {
	case "jpeg":
		return "image/jpeg", "jpg", nil
	case "png":
		return "image/png", "png", nil
	case "gif":
		return "image/gif", "gif", nil
	case "webp":
		return "image/webp", "webp", nil
	case "bmp":
		return "image/bmp", "bmp", nil
	case "tiff":
		return "image/tiff", "tiff", nil
	default:
		return "", "", fmt.Errorf("unsupported image format %q", format)
	}
}

// IsSupportedFormat reports whether format has a MIME mapping.
func IsSupportedFormat(format string) bool {
	_, _, err := describe(format)
	return err == nil
}
