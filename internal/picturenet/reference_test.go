// SPDX-License-Identifier: AGPL-3.0-or-later

package picturenet_test

import (
	"compress/gzip"
	"encoding/json"
	"image"
	"image/color"
	"math"
	"os"
	"slices"
	"testing"

	"imvault/internal/picturenet"
	"imvault/internal/picturenet/weights"
	"imvault/internal/testutil/drawings"
)

// reference holds what the published models answer, run by their own
// libraries: with their weights as published, and as stored here.
type reference struct {
	Pictures map[string]struct{ Float, Packed []float64 }
	Words    []struct {
		Text          string
		IDs           []int
		Float, Packed []float64
	}
	Faces map[string][][5]float64
}

func readReference(t *testing.T) reference {
	t.Helper()
	file, err := os.Open("testdata/reference.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unpacked, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	var r reference
	if err := json.NewDecoder(unpacked).Decode(&r); err != nil {
		t.Fatal(err)
	}
	if len(r.Pictures) != 5 || len(r.Words) != 12 || len(r.Faces) != 5 {
		t.Fatal("the reference is not whole")
	}
	return r
}

var drawn = map[string]image.Image{
	"red":    drawings.Circle(color.RGBA{220, 30, 30, 255}, 300),
	"blue":   drawings.Square(color.RGBA{30, 60, 210, 255}, 300),
	"sunset": drawings.Sunset(500, 300),
	"face":   drawings.Face(400, 500, 260),
	"faces":  drawings.Faces(1500, 900, 190, [2]float64{.2, .4}, [2]float64{.5, .5}, [2]float64{.8, .35}),
}

func cosine(m picturenet.Meaning, want []float64) float64 {
	var both, a, b float64
	for i, v := range m {
		both += float64(v) * want[i]
		a += float64(v) * float64(v)
		b += want[i] * want[i]
	}
	return both / math.Sqrt(a*b)
}

func TestPicturesAgreeWithTheReference(t *testing.T) {
	net, err := weights.Pictures()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range readReference(t).Pictures {
		got, err := net.Read(t.Context(), drawn[name])
		if err != nil {
			t.Fatal(err)
		}
		packed, float := cosine(got, want.Packed), cosine(got, want.Float)
		t.Logf("%s: %.6f as stored, %.6f as published", name, packed, float)
		if packed < 0.9988 || float < 0.998 {
			t.Errorf("%s differs from the reference", name)
		}
	}
}

func TestWordsAgreeWithTheReference(t *testing.T) {
	net, err := weights.Words()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range readReference(t).Words {
		if got := net.Split(want.Text); !slices.Equal(got, want.IDs) {
			t.Errorf("%.40q splits into %v, not %v", want.Text, got, want.IDs)
		}
		got, err := net.Read(want.Text)
		if err != nil {
			t.Fatal(err)
		}
		packed, float := cosine(got, want.Packed), cosine(got, want.Float)
		t.Logf("%.40q: %.6f as stored, %.6f as published", want.Text, packed, float)
		if packed < 0.9995 || float < 0.999 {
			t.Errorf("%.40q differs from the reference", want.Text)
		}
	}
}

func TestFacesAgreeWithTheReference(t *testing.T) {
	net, err := weights.Faces()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range readReference(t).Faces {
		got, err := net.Find(t.Context(), drawn[name], 0.5)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Errorf("%s has %d faces, not %d", name, len(got), len(want))
			continue
		}
		// Those found with the same certainty may come in either order.
		byPlace := func(a, b [5]float64) int { return int(math.Copysign(1, a[0]-b[0])) }
		found := make([][5]float64, len(got))
		for i, f := range got {
			found[i] = [5]float64{float64(f.X), float64(f.Y), float64(f.Width), float64(f.Height), float64(f.Sure)}
		}
		slices.SortFunc(found, byPlace)
		slices.SortFunc(want, byPlace)
		for i := range want {
			for j := range want[i] {
				if math.Abs(found[i][j]-want[i][j]) > 0.01 {
					t.Errorf("%s: face %d is %.4f, not %.4f", name, i, found[i], want[i])
					break
				}
			}
		}
	}
}

func BenchmarkPicture(b *testing.B) {
	net, err := weights.Pictures()
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := net.Read(b.Context(), drawn["face"]); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWords(b *testing.B) {
	net, err := weights.Words()
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := net.Read("a photo of a dog on the beach"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFaces(b *testing.B) {
	net, err := weights.Faces()
	if err != nil {
		b.Fatal(err)
	}
	big := drawings.Face(1024, 768, 260)
	for b.Loop() {
		if _, err := net.Find(b.Context(), big, 0.6); err != nil {
			b.Fatal(err)
		}
	}
}
