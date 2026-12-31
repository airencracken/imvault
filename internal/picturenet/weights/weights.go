// SPDX-License-Identifier: AGPL-3.0-or-later

// Package weights holds what the nets in picturenet learned. It is a package
// of its own because it makes a program about 23 MiB larger. README.md names
// the sources, and LICENSES.txt has their licenses, which
// must go with every program that contains them.
package weights

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"fmt"
	"io"

	"imvault/internal/picturenet"
)

//go:embed pictures.bin
var pictures []byte

//go:embed words.bin
var words []byte

//go:embed merges.txt.gz
var merges []byte

//go:embed faces.bin
var faces []byte

// Pictures loads the picture half of TinyCLIP.
func Pictures() (*picturenet.Pictures, error) { return picturenet.NewPictures(pictures) }

// Words loads the word half of TinyCLIP.
func Words() (*picturenet.Words, error) {
	unpacked, err := gzip.NewReader(bytes.NewReader(merges))
	if err != nil {
		return nil, fmt.Errorf("open the list of merges: %w", err)
	}
	list, err := io.ReadAll(unpacked)
	if err != nil {
		return nil, fmt.Errorf("read the list of merges: %w", err)
	}
	return picturenet.NewWords(words, string(list))
}

// Faces loads YuNet.
func Faces() (*picturenet.Faces, error) { return picturenet.NewFaces(faces) }
