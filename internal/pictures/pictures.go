// SPDX-License-Identifier: AGPL-3.0-or-later

// Package pictures looks at photos for the library: what they show, as numbers
// that can be compared with each other and with words, and where faces are. It
// runs on this server alone, and never says whose face it is.
package pictures

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // previews may be of any kind Imvault writes
	_ "image/jpeg" //
	_ "image/png"  //
	"sync"
	"time"

	_ "golang.org/x/image/webp" //

	"imvault/internal/picturenet"
	"imvault/internal/picturenet/weights"
)

const (
	// Version is stored with each result. Raise it when results change, and
	// every photo is looked at again.
	Version = 1

	// faceSure is how sure the net must be of a face.
	faceSure = 0.7

	// MaxPixels bounds the picture opened to look at it.
	MaxPixels = 24 << 20
	maxSide   = 16384

	// keepFor is how long the nets stay in memory without work.
	keepFor = 2 * time.Minute
)

// ErrUnreadable means that a photo cannot be looked at, now or later.
var ErrUnreadable = errors.New("the picture cannot be read")

// Sight is what was seen in one photo.
type Sight struct {
	Meaning picturenet.Meaning
	Faces   []picturenet.Face
}

// Reader loads the nets when they are first needed and lets go of them when
// they are idle. It may be used by several goroutines; photos take turns.
type Reader struct {
	photos held[eyes]
	words  held[ears]
}

// eyes are the two nets that look at photos.
type eyes struct {
	pictures *picturenet.Pictures
	faces    *picturenet.Faces
}

// ears are the net that reads words, and what common words mean to it.
type ears struct {
	words  *picturenet.Words
	common Common
}

// NewReader returns a reader that has loaded nothing yet.
func NewReader() *Reader {
	return &Reader{
		photos: held[eyes]{load: loadEyes, keep: keepFor},
		words:  held[ears]{load: loadEars, keep: keepFor},
	}
}

func loadEyes() (e eyes, err error) {
	if e.pictures, err = weights.Pictures(); err != nil {
		return e, err
	}
	e.faces, err = weights.Faces()
	return e, err
}

func loadEars() (e ears, err error) {
	if e.words, err = weights.Words(); err != nil {
		return e, err
	}
	plain := make([]picturenet.Meaning, len(plainWords))
	for i, text := range plainWords {
		if plain[i], err = e.words.Read(text); err != nil {
			return e, err
		}
	}
	if e.common.Plain, err = picturenet.Average(plain); err != nil {
		return e, err
	}
	e.common.words = map[string]picturenet.Meaning{}
	for _, word := range commonWords() {
		if e.common.words[word], err = e.words.Read(caption + word); err != nil {
			return e, err
		}
	}
	return e, nil
}

// caption goes before the words of a search. The net learned from captions,
// and with one it finds something for a few more words.
const caption = "a photo of "

// Words returns which photos a search is for.
func (r *Reader) Words(text string) (Wanted, error) {
	net, done, err := r.words.use()
	if err != nil {
		return Wanted{}, err
	}
	defer done()
	words, err := net.words.Read(caption + text)
	if err != nil {
		return Wanted{}, err
	}
	return LikeWords(text, net.words.Knows(text), words, net.common), nil
}

// Look opens a stored preview and looks at it. An error that wraps
// ErrUnreadable says not to try this picture again.
func (r *Reader) Look(ctx context.Context, preview []byte) (sight Sight, err error) {
	defer func() {
		if p := recover(); p != nil {
			sight, err = Sight{}, fmt.Errorf("%w: %v", ErrUnreadable, p)
		}
	}()
	img, err := open(preview)
	if err != nil {
		return Sight{}, err
	}
	nets, done, err := r.photos.use()
	if err != nil {
		return Sight{}, err
	}
	defer done()
	if sight.Meaning, err = nets.pictures.Read(ctx, img); err != nil {
		return Sight{}, unreadable(ctx, err)
	}
	if sight.Faces, err = nets.faces.Find(ctx, img, faceSure); err != nil {
		return Sight{}, unreadable(ctx, err)
	}
	return sight, nil
}

// unreadable tells a picture that will never work from being interrupted.
func unreadable(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("%w: %w", ErrUnreadable, err)
}

// open checks the size a picture claims before making room for it.
func open(raw []byte) (image.Image, error) {
	about, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	if about.Width < 1 || about.Height < 1 || about.Width > maxSide || about.Height > maxSide || about.Width*about.Height > MaxPixels {
		return nil, fmt.Errorf("%w: it is %d by %d pixels", ErrUnreadable, about.Width, about.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	return img, nil
}

// held is something large that is loaded for work and dropped when idle. One
// user at a time holds it.
type held[T any] struct {
	load func() (T, error)
	keep time.Duration

	mu     sync.Mutex
	loaded bool
	value  T
	uses   int
}

// use returns the value. Others wait until done is called.
func (h *held[T]) use() (value T, done func(), err error) {
	h.mu.Lock()
	if !h.loaded {
		if h.value, err = h.load(); err != nil {
			h.mu.Unlock()
			return value, nil, err
		}
		h.loaded = true
	}
	h.uses++
	turn := h.uses
	return h.value, func() {
		time.AfterFunc(h.keep, func() { h.drop(turn) })
		h.mu.Unlock()
	}, nil
}

// drop lets go of the value unless somebody used it since.
func (h *held[T]) drop(turn int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.uses == turn {
		var nothing T
		h.value, h.loaded = nothing, false
	}
}
