// SPDX-License-Identifier: AGPL-3.0-or-later

package picturenet

import (
	"fmt"

	"github.com/airencracken/comfylib/smallnet"
)

// formatName starts a file of weights. The tensors follow in the order the
// nets read them: tables as smallnet stores them, and anything else as plain
// floats.
const formatName = "picturenet 1\n"

// ErrWeights means that weights are damaged or belong to another net.
var ErrWeights = smallnet.ErrDamaged

// Header starts a file of weights.
func Header() []byte { return []byte(formatName) }

// reader adds the layers the nets are made of.
type reader struct{ *smallnet.Reader }

func newReader(data []byte) reader { return reader{smallnet.NewReader(data, formatName)} }

func (r reader) values(rows, columns int) []float32 { return r.Table(rows, columns).Values() }

func (r reader) norm() layerNorm {
	scale := r.Floats(width)
	return layerNorm{scale, r.Floats(width)}
}

func (r reader) linear(in, out int) linear {
	weights := r.values(out, in)
	return linear{weights, r.Floats(out), in, out}
}

func (r reader) finish(name string) error {
	if err := r.Finish(); err != nil {
		return fmt.Errorf("read the %s net: %w", name, err)
	}
	return nil
}
