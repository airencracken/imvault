// SPDX-License-Identifier: AGPL-3.0-or-later

// Package photolook measures how a photo looks, so that copies of it can be
// found after resizing or saving again, and blurry ones pointed out.
//
// It works on the preview Imvault already keeps and uses plain arithmetic. It
// cannot say what is in a photo, and does not find cropped, turned or mirrored
// copies.
package photolook

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg" // previews are JPEG, or PNG when they have transparency
	_ "image/png"
	"math"
	"math/bits"
	"slices"

	"github.com/disintegration/imaging"
)

// Version changes whenever a measurement would come out differently, so that
// stored ones are taken again.
const Version = 1

const (
	// MaxSide is the longest side measured. Larger previews are scaled down
	// first, so that sharpness means the same on every server.
	MaxSide = 1600
	// minSharpSide is the longest side below which a photo is too small to
	// call blurry.
	minSharpSide = 640
	// maxPreview bounds what is decoded, whatever a server's preview size.
	maxPreview = 8192

	small    = 32 // the side of the small copy everything but sharpness uses
	gridSide = 16
	// GridSize is the length of Look.Grid.
	GridSize = gridSide * gridSide
	// flatSpread is the spread of brightness under which a picture is blank
	// as far as comparing goes: any two blank pages look alike.
	flatSpread = 6.0

	tiles = 8
	// An edge is a change of edgeContrast levels within reach pixels each way.
	reach        = 4
	edgeContrast = 24
	minEdges     = 40
	minEdgeTiles = 6
	steepness    = 100
)

// The cut-offs were chosen on 812 holiday photos and checked on 679 others;
// see docs/library.md.
const (
	maxHashDistance = 10
	minGridMatch    = 0.94
	maxShapeChange  = 1.06
	// BlurryBelow is the sharpness under which a photo is listed as blurry.
	BlurryBelow = 0.42
)

// ErrUnreadable means that the picture itself cannot be measured, so there is
// no point in trying the same one again.
var ErrUnreadable = errors.New("picture cannot be measured")

// Look is what is kept about how a photo looks.
type Look struct {
	// Comparable is false for a blank picture, which has no Hash or Grid.
	Comparable bool
	Hash       uint64
	Grid       []byte // brightness, 16 by 16
	// Judged is false when sharpness would mean nothing: for small, blank and
	// see-through pictures.
	Judged bool
	Sharp  float64
}

// Blurry reports whether the photo has no sharp part.
func (l Look) Blurry() bool { return l.Judged && l.Sharp < BlurryBelow }

// Measure reads an encoded preview.
func Measure(raw []byte) (Look, error) {
	size, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return Look{}, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	if size.Width < 1 || size.Height < 1 || size.Width > maxPreview || size.Height > maxPreview {
		return Look{}, fmt.Errorf("%w: %d by %d pixels", ErrUnreadable, size.Width, size.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return Look{}, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	return measure(img), nil
}

func measure(img image.Image) Look {
	clear := !opaque(img)
	if clear {
		img = onWhite(img)
	}
	if b := img.Bounds(); max(b.Dx(), b.Dy()) > MaxSide {
		img = imaging.Fit(img, MaxSide, MaxSide, imaging.Box)
	}
	light, w, h := brightness(img)
	tiny := shrink(light, w, h)
	look := Look{Comparable: spread(tiny) >= flatSpread}
	if look.Comparable {
		look.Hash, look.Grid = hash(tiny), grid(tiny)
	}
	if look.Comparable && !clear && max(w, h) >= minSharpSide && min(w, h) >= 4*tiles {
		look.Sharp, look.Judged = sharpness(light, w, h)
	}
	return look
}

func opaque(img image.Image) bool {
	o, ok := img.(interface{ Opaque() bool })
	return !ok || o.Opaque()
}

func onWhite(img image.Image) image.Image {
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Over)
	return out
}

// brightness is each pixel's brightness, row by row.
func brightness(img image.Image) (light []uint8, w, h int) {
	b := img.Bounds()
	w, h = b.Dx(), b.Dy()
	light = make([]uint8, w*h)
	if y, ok := img.(*image.YCbCr); ok {
		for row := range h {
			copy(light[row*w:(row+1)*w], y.Y[y.YOffset(b.Min.X, b.Min.Y+row):])
		}
		return light, w, h
	}
	for row := range h {
		for col := range w {
			light[row*w+col] = color.GrayModel.Convert(img.At(b.Min.X+col, b.Min.Y+row)).(color.Gray).Y
		}
	}
	return light, w, h
}

// shrink averages the picture into small by small squares, whatever its shape.
func shrink(light []uint8, w, h int) []float64 {
	out := make([]float64, small*small)
	for y := range small {
		top, bottom := y*h/small, max((y+1)*h/small, y*h/small+1)
		for x := range small {
			left, right := x*w/small, max((x+1)*w/small, x*w/small+1)
			sum := 0
			for row := top; row < bottom; row++ {
				for _, v := range light[row*w+left : row*w+right] {
					sum += int(v)
				}
			}
			out[y*small+x] = float64(sum) / float64((bottom-top)*(right-left))
		}
	}
	return out
}

func spread(v []float64) float64 {
	mean, sum := 0.0, 0.0
	for _, x := range v {
		mean += x / float64(len(v))
	}
	for _, x := range v {
		sum += (x - mean) * (x - mean)
	}
	return math.Sqrt(sum / float64(len(v)))
}

// waves[u][x] is a slow wave across the small copy, used to describe it.
var waves = func() (out [8][small]float64) {
	for u := range out {
		for x := range small {
			out[u][x] = math.Cos(float64((2*x+1)*(u+1)) * math.Pi / (2 * small))
		}
	}
	return out
}()

// hash says for each of 64 slow patterns of light and dark whether the picture
// has more of it than of most others. Saving a photo again barely moves them.
func hash(tiny []float64) uint64 {
	var strength [64]float64
	for v := range 8 {
		for u := range 8 {
			sum := 0.0
			for y := range small {
				for x := range small {
					sum += tiny[y*small+x] * waves[u][x] * waves[v][y]
				}
			}
			strength[v*8+u] = sum
		}
	}
	sorted := slices.Sorted(slices.Values(strength[:]))
	middle := (sorted[31] + sorted[32]) / 2
	var out uint64
	for i, s := range strength {
		if s > middle {
			out |= 1 << i
		}
	}
	return out
}

func grid(tiny []float64) []byte {
	out := make([]byte, GridSize)
	for y := range gridSide {
		for x := range gridSide {
			a := y*2*small + x*2
			out[y*gridSide+x] = uint8(math.Round((tiny[a] + tiny[a+1] + tiny[a+small] + tiny[a+small+1]) / 4))
		}
	}
	return out
}

// sharpness is how much of the change across an edge happens within two pixels
// of the eight around it, from about 0.25 for a soft slope to 1 for a crisp
// edge. It asks how wide edges are and not how strong, so fog, dusk and other
// low contrast do not count as blur. It is taken in the direction where edges
// are softest, since a shaken camera smears only one, and where the photo is
// sharpest, so that a soft background is fine. It is not judged without edges.
func sharpness(light []uint8, w, h int) (sharp float64, judged bool) {
	softest := math.Inf(1)
	// Each direction is judged over the whole photo: a horizon stays crisp
	// when the camera shakes along it.
	for _, step := range [4]int{1, w, w + 1, w - 1} {
		var found []float64
		for tile := range tiles * tiles {
			if share, ok := tileSharpness(light, w, h, step, tile%tiles, tile/tiles); ok {
				found = append(found, share)
			}
		}
		if len(found) >= minEdgeTiles {
			slices.Sort(found)
			softest = min(softest, found[len(found)*9/10])
		}
	}
	if math.IsInf(softest, 1) {
		return 0, false
	}
	return softest, true
}

// tileSharpness looks at the edges across one direction in one tile.
func tileSharpness(light []uint8, w, h, step, tx, ty int) (float64, bool) {
	top, bottom := max(reach, ty*h/tiles), min(h-reach, (ty+1)*h/tiles)
	left, right := max(reach, tx*w/tiles), min(w-reach, (tx+1)*w/tiles)
	var counts [steepness + 1]int
	edges := 0
	for y := top; y < bottom; y++ {
		for p := y*w + left; p < y*w+right; p++ {
			across := distance(light[p+reach*step], light[p-reach*step])
			if across >= edgeContrast {
				counts[min(steepness, distance(light[p+step], light[p-step])*steepness/across)]++
				edges++
			}
		}
	}
	return topShare(counts[:], edges), edges >= minEdges
}

func distance(a, b uint8) int { return int(max(a, b) - min(a, b)) }

// topShare is the steepness that a fifth of the edges reach.
func topShare(counts []int, edges int) float64 {
	left := edges / 5
	for i := len(counts) - 1; i > 0; i-- {
		if left -= counts[i]; left < 0 {
			return float64(i) / steepness
		}
	}
	return 0
}

// Near reports whether two hashes are close enough for Same to be worth asking.
func Near(a, b uint64) bool { return bits.OnesCount64(a^b) <= maxHashDistance }

// Same reports whether two photos look like copies of one picture. The shapes
// are width divided by height.
func Same(a, b Look, shapeA, shapeB float64) bool {
	if !a.Comparable || !b.Comparable || !(shapeA > 0) || !(shapeB > 0) || max(shapeA/shapeB, shapeB/shapeA) > maxShapeChange {
		return false
	}
	return Near(a.Hash, b.Hash) && match(a.Grid, b.Grid) >= minGridMatch
}

// match is how closely two grids follow each other, from -1 to 1, whatever
// their overall brightness and contrast.
func match(a, b []byte) float64 {
	if len(a) != GridSize || len(b) != GridSize {
		return -1
	}
	var sumA, sumB, aa, bb, ab float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		sumA, sumB, aa, bb, ab = sumA+x, sumB+y, aa+x*x, bb+y*y, ab+x*y
	}
	varA, varB := aa-sumA*sumA/GridSize, bb-sumB*sumB/GridSize
	if varA <= 0 || varB <= 0 {
		return -1
	}
	return (ab - sumA*sumB/GridSize) / math.Sqrt(varA*varB)
}
