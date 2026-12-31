// SPDX-License-Identifier: AGPL-3.0-or-later

package picturenet

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// The weights are stored one tensor after another in the order the nets read
// them, after a line naming the format. A table is stored as one byte a value,
// each row after the float32 it is scaled by; anything else as float32.
const formatName = "picturenet 1\n"

// ErrWeights means that weights are damaged or belong to another net.
var ErrWeights = errors.New("picturenet: damaged weights")

// Pack turns rows of values into the stored form of a table. It panics when
// the values do not divide into rows.
func Pack(out []byte, values []float32, columns int) []byte {
	if columns < 1 || len(values)%columns != 0 {
		panic("picturenet: uneven table")
	}
	for ; len(values) > 0; values = values[columns:] {
		row := values[:columns]
		var most float32
		for _, v := range row {
			most = max(most, float32(math.Abs(float64(v))))
		}
		scale := most / math.MaxInt8
		out = binary.LittleEndian.AppendUint32(out, math.Float32bits(scale))
		for _, v := range row {
			var q int8
			if scale > 0 {
				q = int8(math.RoundToEven(float64(v / scale)))
			}
			out = append(out, byte(q))
		}
	}
	return out
}

// PackPlain appends values as they are.
func PackPlain(out []byte, values []float32) []byte {
	for _, v := range values {
		out = binary.LittleEndian.AppendUint32(out, math.Float32bits(v))
	}
	return out
}

// Header starts a file of weights.
func Header() []byte { return []byte(formatName) }

// reader hands out tensors in order and remembers the first failure.
type reader struct {
	data []byte
	err  error
}

func newReader(data []byte) *reader {
	r := &reader{data: data}
	if string(r.take(len(formatName))) != formatName && r.err == nil {
		r.err = ErrWeights
	}
	return r
}

func (r *reader) take(n int) []byte {
	if r.err != nil || len(r.data) < n {
		if r.err == nil {
			r.err = ErrWeights
		}
		return make([]byte, n)
	}
	out := r.data[:n:n]
	r.data = r.data[n:]
	return out
}

func (r *reader) plain(n int) []float32 {
	raw := r.take(4 * n)
	out := make([]float32, n)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
	}
	return out
}

// packed returns the stored form of a table, to unpack rows of it later.
func (r *reader) packed(rows, columns int) packedTable {
	return packedTable{r.take(rows * (4 + columns)), columns}
}

func (r *reader) table(rows, columns int) []float32 {
	stored := r.packed(rows, columns)
	out := make([]float32, rows*columns)
	for i := range rows {
		stored.row(i, out[i*columns:][:columns])
	}
	return out
}

func (r *reader) norm() layerNorm {
	scale := r.plain(width)
	return layerNorm{scale, r.plain(width)}
}

func (r *reader) linear(in, out int) linear {
	weights := r.table(out, in)
	return linear{weights, r.plain(out), in, out}
}

func (r *reader) finish(name string) error {
	if r.err == nil && len(r.data) != 0 {
		r.err = ErrWeights
	}
	if r.err != nil {
		return fmt.Errorf("read the %s net: %w", name, r.err)
	}
	return nil
}

type packedTable struct {
	data    []byte
	columns int
}

func (t packedTable) row(i int, out []float32) {
	row := t.data[i*(4+t.columns):][:4+t.columns]
	scale := math.Float32frombits(binary.LittleEndian.Uint32(row))
	for j, q := range row[4:] {
		out[j] = scale * float32(int8(q))
	}
}
