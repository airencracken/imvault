// SPDX-License-Identifier: AGPL-3.0-or-later

package picturenet

import (
	"cmp"
	"context"
	"image"
	"math"
	"slices"

	"github.com/disintegration/imaging"
)

const (
	// FaceSide is the longest side faces are looked for on. Larger pictures
	// are made smaller first, and small ones are never enlarged.
	FaceSide = 1024
	// MostFaces bounds the answer for one picture.
	MostFaces = 200

	coarsest    = 32  // the net halves a picture five times
	overlapping = 0.3 // how much two finds may share and still be two faces
)

// Face is where a face is, as parts of the picture's width and height, and how
// sure the net is, from 0 to 1.
type Face struct{ X, Y, Width, Height, Sure float32 }

// Faces finds faces. It may be used by several goroutines at once.
type Faces struct {
	first  convolution
	stages [6][]unit
	joins  [3]unit
	// For each of three sizes: how likely a face and a thing are, and the box.
	looks, things, boxes [3]unit
}

// convolution is the first layer: it halves the picture.
type convolution struct {
	weights, bias []float32
	out           int
}

// unit mixes the channels of each pixel and then looks at its neighbors.
type unit struct {
	mix, mixBias, near, nearBias []float32
	in, out                      int
	cut                          bool // nothing below zero passes
}

// FaceLayers lists, in stored order, the channels in and out of every unit
// after the first layer.
func FaceLayers() [][2]int {
	layers := [][2]int{{16, 16}, {16, 16}, {16, 32}, {32, 32}, {32, 64}}
	for range 9 { // the rest of the stages and the joins
		layers = append(layers, [2]int{64, 64})
	}
	for _, out := range []int{1, 4, 1} {
		for range 3 {
			layers = append(layers, [2]int{64, out})
		}
	}
	return layers
}

// NewFaces reads the weights of the face finder.
func NewFaces(weights []byte) (*Faces, error) {
	r := newReader(weights)
	f := &Faces{first: convolution{r.Floats(16 * 3 * 9), r.Floats(16), 16}}
	layers := FaceLayers()
	next := func(cut bool) unit {
		in, out := layers[0][0], layers[0][1]
		layers = layers[1:]
		return unit{r.Floats(out * in), r.Floats(out), r.Floats(out * 9), r.Floats(out), in, out, cut}
	}
	for i, units := range []int{1, 2, 2, 2, 2, 2} {
		for range units {
			f.stages[i] = append(f.stages[i], next(true))
		}
	}
	for i := range f.joins {
		f.joins[i] = next(true)
	}
	for _, group := range []*[3]unit{&f.looks, &f.boxes, &f.things} {
		for i := range group {
			group[i] = next(false)
		}
	}
	return f, r.finish("face")
}

// Find returns the faces the net is at least this sure of, surest first. It
// stops early when ctx is canceled.
func (f *Faces) Find(ctx context.Context, img image.Image, sure float32) ([]Face, error) {
	if img.Bounds().Empty() {
		return nil, ErrNoResult
	}
	if img.Bounds().Dx() > FaceSide || img.Bounds().Dy() > FaceSide {
		img = imaging.Fit(img, FaceSide, FaceSide, imaging.Box)
	}
	levels, err := f.run(ctx, facePlanes(img))
	if err != nil {
		return nil, err
	}
	var found []Face
	for _, l := range levels {
		found = append(found, l.faces(sure)...)
	}
	return distinct(found, float32(img.Bounds().Dx()), float32(img.Bounds().Dy())), nil
}

// planes is a picture or what a layer made of it, one channel after another.
type planes struct {
	values                  []float32
	channels, width, height int
}

func newPlanes(channels, width, height int) planes {
	return planes{make([]float32, channels*width*height), channels, width, height}
}

func (p planes) row(channel, y int) []float32 {
	return p.values[(channel*p.height+y)*p.width:][:p.width]
}

// facePlanes lays a picture out in the net's order, blue first, and fills it
// up to a size that can be halved five times.
func facePlanes(img image.Image) planes {
	flat := imaging.Clone(img)
	w, h := flat.Rect.Dx(), flat.Rect.Dy()
	up := func(n int) int { return (n + coarsest - 1) / coarsest * coarsest }
	out := newPlanes(3, up(w), up(h))
	for y := range h {
		blues, greens, reds := out.row(0, y), out.row(1, y), out.row(2, y)
		for x := range w {
			red, green, blue := onWhite(flat.Pix[flat.PixOffset(x, y):][:4])
			blues[x], greens[x], reds[x] = 255*blue, 255*green, 255*red
		}
	}
	return out
}

// run returns what the net says at each of its three sizes.
func (f *Faces) run(ctx context.Context, input planes) ([3]level, error) {
	x := f.first.run(input)
	var kept [6]planes
	for i, units := range f.stages {
		if i != 0 && i != 2 {
			x = halve(x)
		}
		for _, u := range units {
			if err := ctx.Err(); err != nil {
				return [3]level{}, err
			}
			x = u.run(x)
		}
		kept[i] = x
	}
	var out [3]level
	above := kept[5]
	for i := 2; i >= 0; i-- {
		if i < 2 {
			above = addDoubled(kept[3+i], above)
		}
		above = f.joins[i].run(above)
		out[i] = level{f.looks[i].run(above), f.things[i].run(above), f.boxes[i].run(above), 8 << i}
	}
	return out, ctx.Err()
}

// around returns the rows above, at and below y, with a zero at each end.
func around(x planes, channel, y int, memory *[3][]float32) (rows [3][]float32) {
	for i := range rows {
		rows[i] = memory[i][:x.width+2]
		if at := y + i - 1; at >= 0 && at < x.height {
			copy(rows[i][1:], x.row(channel, at))
		} else {
			clear(rows[i])
		}
	}
	return rows
}

func rowMemory(width int) *[3][]float32 {
	return &[3][]float32{make([]float32, width+2), make([]float32, width+2), make([]float32, width+2)}
}

func (c convolution) run(x planes) planes {
	out := newPlanes(c.out, x.width/2, x.height/2)
	memory := rowMemory(x.width)
	for y := range out.height {
		for in := range x.channels {
			rows := around(x, in, 2*y, memory)
			for o := range c.out {
				w := c.weights[(o*x.channels+in)*9:][:9]
				result := out.row(o, y)
				for i := range result {
					a, b, d := rows[0][2*i:][:3], rows[1][2*i:][:3], rows[2][2*i:][:3]
					result[i] += a[0]*w[0] + a[1]*w[1] + a[2]*w[2] + b[0]*w[3] + b[1]*w[4] + b[2]*w[5] + d[0]*w[6] + d[1]*w[7] + d[2]*w[8]
				}
			}
		}
		for o := range c.out {
			finish(out.row(o, y), c.bias[o], true)
		}
	}
	return out
}

func finish(row []float32, bias float32, cut bool) {
	for i, v := range row {
		v += bias
		if cut && !(v > 0) {
			v = 0
		}
		row[i] = v
	}
}

// run keeps only three rows of the mixed channels, not a whole copy: on a large
// picture that saves most of the memory.
func (u unit) run(x planes) planes {
	out := newPlanes(u.out, x.width, x.height)
	stride := x.width + 2 // a zero at each end
	above, here, below := make([]float32, u.out*stride), make([]float32, u.out*stride), make([]float32, u.out*stride)
	u.blend(x, 0, below)
	for y := range x.height {
		above, here, below = here, below, above
		if y+1 < x.height {
			u.blend(x, y+1, below)
		} else {
			clear(below)
		}
		for o := range u.out {
			w, result := u.near[o*9:][:9], out.row(o, y)
			a, b, d := above[o*stride:][:len(result)+2], here[o*stride:][:len(result)+2], below[o*stride:][:len(result)+2]
			for i := range result {
				result[i] = a[i]*w[0] + a[i+1]*w[1] + a[i+2]*w[2] + b[i]*w[3] + b[i+1]*w[4] + b[i+2]*w[5] + d[i]*w[6] + d[i+1]*w[7] + d[i+2]*w[8]
			}
			finish(result, u.nearBias[o], u.cut)
		}
	}
	return out
}

// blend mixes the channels of each pixel in row y. u.in divides by 4.
func (u unit) blend(x planes, y int, into []float32) {
	for o := range u.out {
		w := u.mix[o*u.in:][:u.in]
		result := into[o*(x.width+2)+1:][:x.width]
		for i := range result {
			result[i] = u.mixBias[o]
		}
		for in := 0; in < u.in; in += 4 {
			a, b, c, d := x.row(in, y), x.row(in+1, y), x.row(in+2, y), x.row(in+3, y)
			wa, wb, wc, wd := w[in], w[in+1], w[in+2], w[in+3]
			a, b, c, d = a[:len(result)], b[:len(result)], c[:len(result)], d[:len(result)]
			for i := range result {
				result[i] += a[i]*wa + b[i]*wb + c[i]*wc + d[i]*wd
			}
		}
	}
}

// halve keeps the largest of every four pixels.
func halve(x planes) planes {
	out := newPlanes(x.channels, x.width/2, x.height/2)
	for c := range x.channels {
		for y := range out.height {
			a, b := x.row(c, 2*y), x.row(c, 2*y+1)
			result := out.row(c, y)
			for i := range result {
				result[i] = max(a[2*i], a[2*i+1], b[2*i], b[2*i+1])
			}
		}
	}
	return out
}

// addDoubled adds a picture half the size to x.
func addDoubled(x, half planes) planes {
	out := newPlanes(x.channels, x.width, x.height)
	for c := range x.channels {
		for y := range x.height {
			a, b, result := x.row(c, y), half.row(c, y/2), out.row(c, y)
			for i := range result {
				result[i] = a[i] + b[i/2]
			}
		}
	}
	return out
}

// level is what the net says about each square of step pixels.
type level struct {
	look, thing, box planes
	step             int
}

// faces returns boxes in pixels.
func (l level) faces(sure float32) []Face {
	var out []Face
	step := float32(l.step)
	for i, look := range l.look.values {
		score := float32(math.Sqrt(sigmoid(look) * sigmoid(l.thing.values[i])))
		if !(score >= sure) {
			continue
		}
		at := func(c int) float32 { return l.box.values[c*len(l.look.values)+i] }
		size := func(c int) float32 { return float32(math.Exp(float64(at(c)))) * step }
		w, h := size(2), size(3)
		x := (float32(i%l.look.width)+at(0))*step - w/2
		y := (float32(i/l.look.width)+at(1))*step - h/2
		out = append(out, Face{x, y, w, h, score})
	}
	return out
}

func sigmoid(x float32) float64 { return 1 / (1 + math.Exp(-float64(x))) }

// distinct drops finds of the same face, and turns the rest into parts of a
// picture of this size.
func distinct(found []Face, width, height float32) []Face {
	slices.SortStableFunc(found, func(a, b Face) int { return cmp.Compare(b.Sure, a.Sure) })
	var kept, out []Face
	for _, f := range found {
		if len(kept) == MostFaces {
			break
		}
		if slices.ContainsFunc(kept, func(k Face) bool { return shared(k, f) > overlapping }) {
			continue
		}
		left, top := max(f.X, 0)/width, max(f.Y, 0)/height
		right, bottom := min((f.X+f.Width)/width, 1), min((f.Y+f.Height)/height, 1)
		if right > left && bottom > top { // false for what is not a number too
			kept = append(kept, f)
			out = append(out, Face{left, top, right - left, bottom - top, f.Sure})
		}
	}
	return out
}

// shared is the part of the area two faces cover that both do.
func shared(a, b Face) float32 {
	w := min(a.X+a.Width, b.X+b.Width) - max(a.X, b.X)
	h := min(a.Y+a.Height, b.Y+b.Height) - max(a.Y, b.Y)
	if w <= 0 || h <= 0 {
		return 0
	}
	return w * h / (a.Width*a.Height + b.Width*b.Height - w*h)
}
