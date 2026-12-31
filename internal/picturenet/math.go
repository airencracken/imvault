// SPDX-License-Identifier: AGPL-3.0-or-later

package picturenet

import "math"

// dot4 multiplies one row of values with four rows of weights at once, which
// is about as quick as plain Go gets.
func dot4(x, a, b, c, d []float32) (s0, s1, s2, s3 float32) {
	a, b, c, d = a[:len(x)], b[:len(x)], c[:len(x)], d[:len(x)]
	for i, v := range x {
		s0 += v * a[i]
		s1 += v * b[i]
		s2 += v * c[i]
		s3 += v * d[i]
	}
	return s0, s1, s2, s3
}

// linear is a layer that mixes in values into out others. out divides by 4.
type linear struct {
	weights, bias []float32
	in, out       int
}

// run applies the layer to each row of x.
func (l linear) run(x, y []float32) {
	for len(x) > 0 {
		row, result := x[:l.in], y[:l.out]
		for o := 0; o < l.out; o += 4 {
			w := l.weights[o*l.in:]
			s0, s1, s2, s3 := dot4(row, w[:l.in], w[l.in:2*l.in], w[2*l.in:3*l.in], w[3*l.in:4*l.in])
			result[o], result[o+1], result[o+2], result[o+3] = s0, s1, s2, s3
		}
		for i, b := range l.bias {
			result[i] += b
		}
		x, y = x[l.in:], y[l.out:]
	}
}

// layerNorm evens out each row of x into y, which may be the same.
type layerNorm struct{ scale, shift []float32 }

func (n layerNorm) run(x, y []float32) {
	width := len(n.scale)
	for len(x) > 0 {
		row, result := x[:width], y[:width]
		var mean, spread float32
		for _, v := range row {
			mean += v
		}
		mean /= float32(width)
		for _, v := range row {
			spread += (v - mean) * (v - mean)
		}
		k := float32(1 / math.Sqrt(float64(spread)/float64(width)+1e-5))
		for i, v := range row {
			result[i] = (v-mean)*k*n.scale[i] + n.shift[i]
		}
		x, y = x[width:], y[width:]
	}
}

const (
	geluReach = 8
	geluSteps = 1024
)

// geluTable holds the bend applied between two layers. Working it out each
// time would take longer than the layers.
var geluTable = func() []float32 {
	table := make([]float32, 2*geluReach*geluSteps+2)
	for i := range table {
		x := float64(i)/geluSteps - geluReach
		table[i] = float32(x * 0.5 * (1 + math.Erf(x/math.Sqrt2)))
	}
	return table
}()

func gelu(x []float32) {
	for i, v := range x {
		switch {
		case v >= geluReach:
		case v > -geluReach:
			at := (v + geluReach) * geluSteps
			k := int(at)
			part := at - float32(k)
			x[i] = geluTable[k]*(1-part) + geluTable[k+1]*part
		default: // also what is not a number
			x[i] = 0
		}
	}
}

func add(x, y []float32) {
	y = y[:len(x)]
	for i, v := range y {
		x[i] += v
	}
}

const (
	width = 256 // the values kept for each piece of a picture or word
	inner = 4 * width
	heads = 4
	share = width / heads
)

// block is one layer of a transformer: every piece looks at the others, and
// then at itself.
type block struct {
	norm1, norm2                     layerNorm
	query, key, value, mix, up, down linear
}

func readBlock(r *reader) block {
	var b block
	b.norm1 = r.norm()
	for _, l := range []*linear{&b.query, &b.key, &b.value, &b.mix} {
		*l = r.linear(width, width)
	}
	b.norm2 = r.norm()
	b.up = r.linear(width, inner)
	b.down = r.linear(inner, width)
	return b
}

// working is the memory a run needs, reused by every block.
type working struct{ h, q, k, v, mixed, wide []float32 }

func newWorking(pieces int) *working {
	row := func(n int) []float32 { return make([]float32, pieces*n) }
	return &working{row(width), row(width), row(width), row(width), row(width), row(inner)}
}

// run changes x in place. With ordered set, a piece sees only those before it.
func (b *block) run(x []float32, w *working, ordered bool) {
	b.norm1.run(x, w.h)
	b.query.run(w.h, w.q)
	b.key.run(w.h, w.k)
	b.value.run(w.h, w.v)
	attend(w, len(x)/width, ordered)
	b.mix.run(w.mixed, w.h)
	add(x, w.h)
	b.norm2.run(x, w.h)
	b.up.run(w.h, w.wide)
	gelu(w.wide)
	b.down.run(w.wide, w.h)
	add(x, w.h)
}

func attend(w *working, pieces int, ordered bool) {
	clear(w.mixed)
	scores := make([]float32, pieces+3)
	part := func(rows []float32, piece, head int) []float32 {
		return rows[piece*width+head*share:][:share]
	}
	for t := range pieces {
		seen := pieces
		if ordered {
			seen = t + 1
		}
		for head := range heads {
			q := part(w.q, t, head)
			key := func(j int) []float32 { return part(w.k, min(j, seen-1), head) }
			for j := 0; j < seen; j += 4 {
				scores[j], scores[j+1], scores[j+2], scores[j+3] = dot4(q, key(j), key(j+1), key(j+2), key(j+3))
			}
			softmax(scores[:seen])
			mixed := part(w.mixed, t, head)
			for j, s := range scores[:seen] {
				for i, v := range part(w.v, j, head) {
					mixed[i] += s * v
				}
			}
		}
	}
}

func softmax(x []float32) {
	const scale = 8 // the square root of share
	most := x[0]
	for _, v := range x {
		most = max(most, v)
	}
	var sum float32
	for i, v := range x {
		x[i] = float32(math.Exp(float64((v - most) / scale)))
		sum += x[i]
	}
	for i := range x {
		x[i] /= sum
	}
}
