// SPDX-License-Identifier: AGPL-3.0-or-later

// Command gennets makes the files in internal/picturenet/weights from the
// published models. It is run by hand when a model changes, never by a build:
//
//	go run ./scripts/gennets -models DIR
//
// DIR holds the files listed in sources, downloaded from the addresses in
// internal/picturenet/weights/README.md.
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/airencracken/comfylib/smallnet"

	"imvault/internal/picturenet"
)

// sources are the published files this was written for.
var sources = map[string]string{
	"model.safetensors": "9339ee3d736344d0ddcaa6c03edc9f89688f08caaea5401220885233da726fcc",
	"tokenizer.json":    "b556ac8c99757ffb677208af34bc8c6721572114111a6e0aaf5fa69ff0b8d842",
	"yunet.onnx":        "8f2383e4dd3cfbb4553ea8718107fc0423210dc964f9f4280604804ed2552fa4",
}

func main() {
	models := flag.String("models", "", "directory with the published files")
	out := flag.String("out", "internal/picturenet/weights", "directory to write to")
	flag.Parse()
	if err := run(*models, *out); err != nil {
		fmt.Fprintln(os.Stderr, "gennets:", err)
		os.Exit(1)
	}
}

func run(models, out string) error {
	files := map[string][]byte{}
	for name, sum := range sources {
		data, err := os.ReadFile(filepath.Join(models, name))
		if err != nil {
			return err
		}
		if got := sha256.Sum256(data); hex.EncodeToString(got[:]) != sum {
			return fmt.Errorf("%s is not the file this was written for", name)
		}
		files[name] = data
	}
	clip, err := readSafetensors(files["model.safetensors"])
	if err != nil {
		return err
	}
	made := map[string][]byte{}
	for name, build := range map[string]func() ([]byte, error){
		"pictures.bin":  clip.pictures,
		"words.bin":     clip.words,
		"merges.txt.gz": func() ([]byte, error) { return mergeList(files["tokenizer.json"]) },
		"faces.bin":     func() ([]byte, error) { return faceWeights(files["yunet.onnx"]) },
	} {
		if made[name], err = build(); err != nil {
			return fmt.Errorf("make %s: %w", name, err)
		}
	}
	for name, data := range made {
		if err := os.WriteFile(filepath.Join(out, name), data, 0o644); err != nil {
			return err
		}
		fmt.Printf("%s: %d bytes\n", name, len(data))
	}
	return nil
}

type tensor struct {
	shape  []int
	values []float32
}

type tensors map[string]tensor

func floats(raw []byte) []float32 {
	out := make([]float32, len(raw)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
	}
	return out
}

func readSafetensors(data []byte) (tensors, error) {
	if len(data) < 8 || binary.LittleEndian.Uint64(data) > uint64(len(data)-8) {
		return nil, errors.New("the model has no header")
	}
	body := data[8+binary.LittleEndian.Uint64(data):]
	var header map[string]json.RawMessage
	if err := json.Unmarshal(data[8:len(data)-len(body)], &header); err != nil {
		return nil, err
	}
	out := tensors{}
	for name, raw := range header {
		var about struct {
			Type    string `json:"dtype"`
			Shape   []int  `json:"shape"`
			Offsets [2]int `json:"data_offsets"`
		}
		if name == "__metadata__" {
			continue
		}
		if err := json.Unmarshal(raw, &about); err != nil {
			return nil, err
		}
		if about.Type == "F32" {
			out[name] = tensor{about.Shape, floats(body[about.Offsets[0]:about.Offsets[1]])}
		}
	}
	return out, nil
}

// packer writes tensors in the order they are read back, and remembers those
// that are missing.
type packer struct {
	from tensors
	out  []byte
	err  error
}

func (p *packer) add(names ...string) {
	for _, name := range names {
		t, ok := p.from[name]
		if !ok {
			p.err = errors.Join(p.err, fmt.Errorf("the model has no %s", name))
			continue
		}
		if len(t.shape) < 2 {
			p.out = smallnet.AppendFloats(p.out, t.values)
		} else {
			p.out = smallnet.AppendTable(p.out, t.values, len(t.values)/t.shape[0])
		}
	}
}

func (p *packer) blocks(prefix string, count int) {
	for i := range count {
		layer := fmt.Sprintf("%s.encoder.layers.%d.", prefix, i)
		for _, part := range strings.Fields("layer_norm1 self_attn.q_proj self_attn.k_proj self_attn.v_proj self_attn.out_proj layer_norm2 mlp.fc1 mlp.fc2") {
			p.add(layer+part+".weight", layer+part+".bias")
		}
	}
}

func (t tensors) pictures() ([]byte, error) {
	p := &packer{from: t, out: picturenet.Header()}
	const model = "vision_model"
	p.add(model+".embeddings.patch_embedding.weight", model+".embeddings.class_embedding", model+".embeddings.position_embedding.weight",
		model+".pre_layrnorm.weight", model+".pre_layrnorm.bias")
	p.blocks(model, 10)
	p.add(model+".post_layernorm.weight", model+".post_layernorm.bias", "visual_projection.weight")
	return p.out, p.err
}

func (t tensors) words() ([]byte, error) {
	p := &packer{from: t, out: picturenet.Header()}
	const model = "text_model"
	p.add(model+".embeddings.token_embedding.weight", model+".embeddings.position_embedding.weight")
	p.blocks(model, 3)
	p.add(model+".final_layer_norm.weight", model+".final_layer_norm.bias", "text_projection.weight")
	return p.out, p.err
}

func mergeList(tokenizer []byte) ([]byte, error) {
	var parsed struct {
		Model struct {
			Vocab  map[string]int `json:"vocab"`
			Merges []string       `json:"merges"`
		} `json:"model"`
	}
	if err := json.Unmarshal(tokenizer, &parsed); err != nil {
		return nil, err
	}
	for i, merge := range parsed.Model.Merges {
		if id, ok := parsed.Model.Vocab[strings.Replace(merge, " ", "", 1)]; !ok || id != 512+i {
			return nil, fmt.Errorf("merge %d is not numbered as expected", i)
		}
	}
	var out bytes.Buffer
	pack, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := pack.Write([]byte(strings.Join(parsed.Model.Merges, "\n") + "\n")); err != nil {
		return nil, err
	}
	if err := pack.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
