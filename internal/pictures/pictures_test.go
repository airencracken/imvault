// SPDX-License-Identifier: AGPL-3.0-or-later

package pictures

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"imvault/internal/picturenet"
	"imvault/internal/testutil/drawings"
)

func encode(t testing.TB, kind string, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	var err error
	switch kind {
	case "jpeg":
		err = jpeg.Encode(&b, img, nil)
	case "gif":
		err = gif.Encode(&b, img, nil)
	default:
		err = png.Encode(&b, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

var reader = NewReader()

func look(t *testing.T, raw []byte) Sight {
	t.Helper()
	sight, err := reader.Look(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return sight
}

// The whole way with the real nets: words find the drawing they describe, a
// changed copy stays near its original, and faces are where they were drawn.
func TestWordsFindPicturesTheyDescribe(t *testing.T) {
	red, blue := color.RGBA{220, 30, 30, 255}, color.RGBA{30, 60, 210, 255}
	seen := map[string]Sight{
		"red":    look(t, encode(t, "png", drawings.Circle(red, 300))),
		"blue":   look(t, encode(t, "gif", drawings.Square(blue, 300))),
		"sunset": look(t, encode(t, "jpeg", drawings.Sunset(500, 300))),
		"face":   look(t, encode(t, "jpeg", drawings.Face(400, 500, 260))),
	}
	for text, want := range map[string]string{"a red circle": "red", "Blue SQUARE": "blue", "sunset over the sea": "sunset"} {
		words, err := reader.Words(text)
		if err != nil {
			t.Fatal(err)
		}
		for name, sight := range seen {
			like := picturenet.Likeness(words, sight.Meaning)
			if (name == want) != (like >= picturenet.Likeness(words, seen[want].Meaning)) {
				t.Errorf("%q is as near %s (%.3f) as %s", text, name, like, want)
			}
		}
	}
	copied := look(t, encode(t, "jpeg", drawings.Sunset(900, 540)))
	if like := picturenet.Likeness(copied.Meaning, seen["sunset"].Meaning); like < 0.95 {
		t.Error("a larger copy is only alike by", like)
	}
	for name, sight := range seen {
		if want := map[string]int{"face": 1}[name]; len(sight.Faces) != want {
			t.Errorf("%s has %d faces", name, len(sight.Faces))
		}
	}
	if f := seen["face"].Faces; len(f) == 1 && (f[0].X > 0.5 || f[0].X+f[0].Width < 0.5 || f[0].Y > 0.5 || f[0].Y+f[0].Height < 0.5) {
		t.Error("the face is not in the middle", f)
	}
	if _, err := reader.Words(" \n"); err != nil {
		t.Error("the caption alone should still be read", err)
	}
}

// claims returns a tiny PNG that says it is this large.
func claims(width, height uint32) []byte {
	head := []byte("IHDR")
	head = binary.BigEndian.AppendUint32(head, width)
	head = binary.BigEndian.AppendUint32(head, height)
	head = append(head, 8, 6, 0, 0, 0)
	out := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0d")
	out = append(out, head...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(head))
}

func TestHostilePicturesAreRefusedOnce(t *testing.T) {
	photo := encode(t, "jpeg", drawings.Sunset(300, 200))
	for name, raw := range map[string][]byte{
		"nothing": nil, "words": []byte("not a picture"), "cut off": photo[:len(photo)/3], "only a header": claims(50, 50),
		// A sound picture, small as a file, that would fill the memory.
		"a sound one too large": encode(t, "png", image.NewGray(image.Rect(0, 0, 6000, 6000))),
		"a huge claim":          claims(1<<30, 1<<30), "a long line": claims(maxSide+1, 1), "too many pixels": claims(8000, 8000),
	} {
		started := time.Now()
		sight, err := reader.Look(t.Context(), raw)
		if !errors.Is(err, ErrUnreadable) || sight.Meaning != nil || sight.Faces != nil {
			t.Errorf("%s: %v %v", name, sight, err)
		}
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("%s took %v", name, took)
		}
	}
	rng := rand.New(rand.NewPCG(1, 1))
	for range 25 { // damage may still leave a picture, but nothing worse
		bad := slices.Clone(photo)
		for range 1 + rng.IntN(20) {
			bad[rng.IntN(len(bad))] = byte(rng.IntN(256))
		}
		if sight, err := reader.Look(t.Context(), bad); err != nil && !errors.Is(err, ErrUnreadable) || err == nil && len(sight.Meaning) != picturenet.Size {
			t.Error("a damaged photo", err)
		}
	}
}

// Being stopped says nothing about the photo, so it is not marked unreadable.
func TestStoppingIsNotAnUnreadablePicture(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := reader.Look(ctx, encode(t, "png", drawings.Circle(color.RGBA{A: 255}, 40)))
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnreadable) {
		t.Fatal(err)
	}
}

// A net that breaks on a picture costs that picture, not the server.
func TestAPanicIsAnUnreadablePicture(t *testing.T) {
	r := NewReader()
	r.photos.load = func() (eyes, error) { return eyes{}, nil } // no nets at all
	raw := encode(t, "png", drawings.Circle(color.RGBA{A: 255}, 40))
	for range 2 { // the second would wait forever if the first kept its turn
		if _, err := r.Look(t.Context(), raw); !errors.Is(err, ErrUnreadable) {
			t.Fatal(err)
		}
	}
	r.photos = held[eyes]{load: func() (eyes, error) { return eyes{}, errors.New("no memory") }}
	if _, err := r.Look(t.Context(), raw); err == nil || errors.Is(err, ErrUnreadable) {
		t.Fatal("without its nets the server cannot say anything about a photo:", err)
	}
}

func TestNetsAreDroppedWhenIdleAndUsedInTurn(t *testing.T) {
	var loads, inside atomic.Int32
	h := &held[int]{load: func() (int, error) { return int(loads.Add(1)), nil }, keep: 30 * time.Millisecond}
	var all sync.WaitGroup
	for range 20 {
		all.Go(func() {
			_, done, err := h.use()
			if err != nil {
				t.Error(err)
				return
			}
			if inside.Add(1) != 1 {
				t.Error("two at once")
			}
			inside.Add(-1)
			done()
		})
	}
	all.Wait()
	if loads.Load() != 1 {
		t.Error("loaded", loads.Load(), "times")
	}
	h.drop(1) // somebody used it since
	if !h.loaded {
		t.Error("dropped while in use")
	}
	deadline := time.Now().Add(10 * time.Second)
	for idle := false; !idle; time.Sleep(5 * time.Millisecond) {
		h.mu.Lock()
		idle = !h.loaded && h.value == 0
		h.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("kept while idle")
		}
	}
	if v, done, err := h.use(); err != nil || v != 2 {
		t.Error("not loaded again", v, err)
	} else {
		done()
	}
}
