// SPDX-License-Identifier: AGPL-3.0-or-later

// Package picturenet runs three small neural nets in plain Go: one that turns
// a picture into a row of numbers, one that turns words into numbers of the
// same kind, so that a picture and words that fit it are alike, and one that
// finds faces.
//
// It says how alike two things are, never what is in a picture, and where a
// face is, never whose it is. It knows nothing about the program using it.
//
// The weights are in the weights package, with their sources and licenses.
package picturenet

import (
	"context"
	"errors"
	"image"
	"math"

	"github.com/disintegration/imaging"
)

const (
	// Size is the length of a Meaning.
	Size = 512

	side       = 224 // the pixels a picture is made to fit, each way
	patch      = 16
	patches    = (side / patch) * (side / patch)
	patchSize  = 3 * patch * patch
	imageDepth = 10
)

// ErrNoResult means that a net gave no usable answer.
var ErrNoResult = errors.New("picturenet: no usable result")

// Meaning is what a picture shows or words say. Only the direction it points
// in matters, so one byte a number is enough.
type Meaning []int8

// newMeaning scales values to use the whole range of a byte.
func newMeaning(values []float32) (Meaning, error) {
	var most float64
	for _, v := range values {
		most = max(most, math.Abs(float64(v)))
	}
	// This also refuses what is not a number, which max passes on.
	if !(most > 1e-12) || math.IsInf(most, 0) {
		return nil, ErrNoResult
	}
	out := make(Meaning, len(values))
	for i, v := range values {
		out[i] = int8(math.RoundToEven(float64(v) / most * math.MaxInt8))
	}
	return out, nil
}

// MeaningOf reads the bytes Bytes returned. It reports false for others.
func MeaningOf(stored []byte) (Meaning, bool) {
	if len(stored) != Size {
		return nil, false
	}
	m := make(Meaning, Size)
	any := false
	for i, b := range stored {
		m[i] = int8(b)
		any = any || b != 0
	}
	return m, any
}

// Bytes is the form to store.
func (m Meaning) Bytes() []byte {
	out := make([]byte, len(m))
	for i, v := range m {
		out[i] = byte(v)
	}
	return out
}

// Likeness is how alike two meanings are, from -1 to 1. Meanings of different
// lengths, or without a direction, are not alike at all.
func Likeness(a, b Meaning) float64 {
	if len(a) != len(b) {
		return 0
	}
	var both, first, second int32
	for i, v := range a {
		x, y := int32(v), int32(b[i])
		both += x * y
		first += x * x
		second += y * y
	}
	if first == 0 || second == 0 {
		return 0
	}
	return float64(both) / math.Sqrt(float64(first)*float64(second))
}

// Average is what meanings have in common. Each counts the same.
func Average(all []Meaning) (Meaning, error) {
	sum := make([]float32, Size)
	for _, m := range all {
		var length float64
		for _, v := range m {
			length += float64(v) * float64(v)
		}
		if len(m) != Size || length == 0 {
			return nil, ErrNoResult
		}
		for i, v := range m {
			sum[i] += float32(float64(v) / math.Sqrt(length))
		}
	}
	return newMeaning(sum)
}

// Pictures turns pictures into meanings. It takes about 32 MiB, and may be
// used by several goroutines at once.
type Pictures struct {
	patch      linear
	start      []float32
	places     []float32
	before     layerNorm
	blocks     [imageDepth]block
	after      layerNorm
	projection linear
}

// NewPictures reads the weights of the picture half.
func NewPictures(weights []byte) (*Pictures, error) {
	r := newReader(weights)
	p := &Pictures{}
	p.patch = linear{weights: r.values(width, patchSize), in: patchSize, out: width}
	p.start = r.Floats(width)
	p.places = r.values(patches+1, width)
	p.before = r.norm()
	for i := range p.blocks {
		p.blocks[i] = readBlock(r)
	}
	p.after = r.norm()
	p.projection = linear{weights: r.values(Size, width), in: width, out: Size}
	return p, r.finish("picture")
}

// Read returns what the middle of a picture shows. It stops early when ctx is
// canceled. How long it takes does not depend on the picture's size.
func (p *Pictures) Read(ctx context.Context, img image.Image) (Meaning, error) {
	if img.Bounds().Empty() {
		return nil, ErrNoResult
	}
	return p.read(ctx, cutPatches(fitSquare(img)))
}

// fitSquare cuts out the middle first, so that a long strip is never enlarged.
func fitSquare(img image.Image) *image.NRGBA {
	edge := min(img.Bounds().Dx(), img.Bounds().Dy())
	return imaging.Resize(imaging.CropCenter(img, edge, edge), side, side, imaging.CatmullRom)
}

// onWhite is a pixel's color, from 0 to 1, on white paper.
func onWhite(pixel []uint8) (red, green, blue float32) {
	alpha := float32(pixel[3]) / 255
	paper := 1 - alpha
	return float32(pixel[0])/255*alpha + paper, float32(pixel[1])/255*alpha + paper, float32(pixel[2])/255*alpha + paper
}

func cutPatches(img *image.NRGBA) []float32 {
	average := [3]float32{0.48145466, 0.4578275, 0.40821073}
	spread := [3]float32{0.26862954, 0.26130258, 0.27577711}
	out := make([]float32, patches*patchSize)
	for y := range side {
		for x := range side {
			red, green, blue := onWhite(img.Pix[img.PixOffset(x, y):][:4])
			at := (y/patch*(side/patch)+x/patch)*patchSize + y%patch*patch + x%patch
			for c, v := range [3]float32{red, green, blue} {
				out[at+c*patch*patch] = (v - average[c]) / spread[c]
			}
		}
	}
	return out
}

func (p *Pictures) read(ctx context.Context, cut []float32) (Meaning, error) {
	x := make([]float32, (patches+1)*width)
	copy(x, p.start)
	p.patch.run(cut, x[width:])
	add(x, p.places)
	p.before.run(x, x)
	w := newWorking(patches + 1)
	for i := range p.blocks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p.blocks[i].run(x, w, false)
	}
	first := x[:width]
	p.after.run(first, first)
	out := make([]float32, Size)
	p.projection.run(first, out)
	return newMeaning(out)
}
