// SPDX-License-Identifier: AGPL-3.0-or-later

package pictures

import (
	"image/color"
	"math"
	"slices"
	"testing"
	"testing/quick"

	"imvault/internal/picturenet"
	"imvault/internal/testutil/drawings"
)

// leaning returns a meaning of length one, near enough, that is this much like
// each of the first axes.
func leaning(parts ...float64) picturenet.Meaning {
	m, rest := make(picturenet.Meaning, picturenet.Size), 1.0
	for i, p := range parts {
		m[i] = int8(math.Round(p * 127))
		rest -= p * p
	}
	m[100] = int8(math.Round(math.Sqrt(rest) * 127))
	return m
}

func TestWordsAreJudgedByWhatIsUsualForThem(t *testing.T) {
	near := func(got, want float64) bool { return math.Abs(got-want) < 0.01 }
	plain := make(picturenet.Meaning, picturenet.Size)
	plain[1] = 127
	for _, c := range []struct {
		name             string
		words            picturenet.Meaning
		sure, near, like float64
	}{
		// 0.34*p-0.02 is usual, and the last column is for the photo below.
		{"distinct words", leaning(0, 0.2), 0.36, 0.128, 0.081},
		{"words like any photo", leaning(0, 0.98), 0.383, 0.393, 0.398},
	} {
		w := LikeWords(c.words, plain)
		if !near(w.Sure, c.sure) || !near(w.Near, c.near) || w.Few != 4 {
			t.Errorf("%s: %+v", c.name, []float64{w.Sure, w.Near, float64(w.Few)})
		}
		photo := make(picturenet.Meaning, picturenet.Size)
		photo[1], photo[50] = 51, 116 // 0.4 like the plain words, more than usual
		if got := w.Score(photo); !near(got, picturenet.Likeness(c.words, photo)-0.058) {
			t.Errorf("%s: scores %.3f", c.name, got)
		}
	}
	w := Wanted{Sure: 0.4, Near: 0.3, Few: 2}
	for _, c := range []struct {
		score  float64
		before int
		want   bool
	}{{0.4, 0, true}, {0.4, 300, true}, {0.39, 1, true}, {0.39, 2, false}, {0.3, 0, true}, {0.29, 0, false}, {math.NaN(), 0, false}} {
		if w.Shows(c.score, c.before) != c.want {
			t.Errorf("%.2f after %d others: %v", c.score, c.before, !c.want)
		}
	}
}

func TestPhotosAreComparedByLikenessAlone(t *testing.T) {
	check := func(a, b [picturenet.Size]int8, before uint8) bool {
		x, y := picturenet.Meaning(a[:]), picturenet.Meaning(b[:])
		w := LikePhoto(x)
		like := picturenet.Likeness(x, y)
		return w.Score(y) == like && w.Shows(like, int(before)) == (like >= 0.65) && w.Shows(w.Score(x), int(before))
	}
	if err := quick.Check(check, nil); err != nil {
		t.Fatal(err)
	}
	if w := LikePhoto(leaning(1)); !w.Shows(0.65, 0) || w.Shows(0.649, 0) {
		t.Error("similar photos start elsewhere", w.Sure, w.Near)
	}
}

// With the real nets and a handful of pictures, words find what is there, and
// words that mean nothing find nothing.
func TestASmallLibraryCanBeSearched(t *testing.T) {
	library := map[string]picturenet.Meaning{
		"red":    look(t, encode(t, "png", drawings.Circle(color.RGBA{220, 30, 30, 255}, 300))).Meaning,
		"blue":   look(t, encode(t, "png", drawings.Square(color.RGBA{30, 60, 210, 255}, 300))).Meaning,
		"sunset": look(t, encode(t, "png", drawings.Sunset(500, 300))).Meaning,
		"face":   look(t, encode(t, "png", drawings.Face(400, 500, 260))).Meaning,
	}
	search := func(text string) (shown []string) {
		w, err := reader.Words(text)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(library))
		for name := range library {
			names = append(names, name)
		}
		slices.SortFunc(names, func(a, b string) int {
			if w.Score(library[a]) > w.Score(library[b]) {
				return -1
			}
			return 1
		})
		for i, name := range names {
			if t.Logf("%-20s %-7s %.3f sure %.3f near %.3f", text, name, w.Score(library[name]), w.Sure, w.Near); w.Shows(w.Score(library[name]), i) {
				shown = append(shown, name)
			}
		}
		return shown
	}
	for text, want := range map[string]string{"a red circle": "red", "a blue square": "blue", "sunset": "sunset", "sunset over the sea": "sunset"} {
		if got := search(text); len(got) == 0 || got[0] != want {
			t.Errorf("%q finds %v", text, got)
		}
	}
	for _, text := range []string{"xyzzy", "asdf", "blorf", "qwerty", "", "a photo of"} {
		if got := search(text); len(got) != 0 {
			t.Errorf("%q finds %v", text, got)
		}
	}
}
