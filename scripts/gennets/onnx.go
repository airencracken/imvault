// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/airencracken/comfylib/smallnet"

	"imvault/internal/picturenet"
)

// An ONNX file is a protocol buffer. Only the few fields needed are read.

var errONNX = errors.New("the face model cannot be read")

// fields calls each for every field of a message that holds bytes.
func fields(message []byte, each func(number uint64, value []byte) error) error {
	for len(message) > 0 {
		key, n := binary.Uvarint(message)
		if n <= 0 {
			return errONNX
		}
		message = message[n:]
		size := uint64(0)
		switch key & 7 {
		case 0:
			if _, n = binary.Uvarint(message); n <= 0 {
				return errONNX
			}
			size = uint64(n)
		case 1:
			size = 8
		case 5:
			size = 4
		case 2:
			if size, n = binary.Uvarint(message); n <= 0 {
				return errONNX
			}
			message = message[n:]
		default:
			return errONNX
		}
		if size > uint64(len(message)) {
			return errONNX
		}
		if key&7 == 2 {
			if err := each(key>>3, message[:size]); err != nil {
				return err
			}
		}
		message = message[size:]
	}
	return nil
}

type faceModel struct {
	convolutions [][]string // the inputs of each, in order
	tensors      map[string][]float32
}

func (f *faceModel) node(value []byte) error {
	var kind string
	var inputs []string
	err := fields(value, func(number uint64, value []byte) error {
		switch number {
		case 1:
			inputs = append(inputs, string(value))
		case 4:
			kind = string(value)
		}
		return nil
	})
	if kind == "Conv" {
		f.convolutions = append(f.convolutions, inputs)
	}
	return err
}

func (f *faceModel) tensor(value []byte) error {
	var name string
	var raw []byte
	err := fields(value, func(number uint64, value []byte) error {
		switch number {
		case 8:
			name = string(value)
		case 9:
			raw = value
		}
		return nil
	})
	f.tensors[name] = floats(raw)
	return err
}

func (f *faceModel) read(model []byte) error {
	return fields(model, func(number uint64, graph []byte) error {
		if number != 7 {
			return nil
		}
		return fields(graph, func(number uint64, value []byte) error {
			switch number {
			case 1:
				return f.node(value)
			case 5:
				return f.tensor(value)
			}
			return nil
		})
	})
}

func faceWeights(model []byte) ([]byte, error) {
	f := &faceModel{tensors: map[string][]float32{}}
	if err := f.read(model); err != nil {
		return nil, err
	}
	out := picturenet.Header()
	add := func(convolution, weights, bias int) error {
		if convolution >= len(f.convolutions) || len(f.convolutions[convolution]) != 3 {
			return errONNX
		}
		w, b := f.tensors[f.convolutions[convolution][1]], f.tensors[f.convolutions[convolution][2]]
		if len(w) != weights || len(b) != bias {
			return fmt.Errorf("layer %d has %d and %d values, not %d and %d", convolution, len(w), len(b), weights, bias)
		}
		out = smallnet.AppendFloats(smallnet.AppendFloats(out, w), b)
		return nil
	}
	if err := add(0, 16*3*9, 16); err != nil {
		return nil, err
	}
	// The graph has the joins from the smallest size to the largest, and ends
	// with the places of eyes, nose and mouth, which are not used.
	order := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 13, 12, 11, 14, 15, 16, 17, 18, 19, 20, 21, 22}
	for i, layer := range picturenet.FaceLayers() {
		in, channels := layer[0], layer[1]
		if err := add(1+2*order[i], in*channels, channels); err != nil {
			return nil, err
		}
		if err := add(2+2*order[i], 9*channels, channels); err != nil {
			return nil, err
		}
	}
	return out, nil
}
