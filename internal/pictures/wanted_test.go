// SPDX-License-Identifier: AGPL-3.0-or-later

package pictures

import (
	"image"
	"image/color"
	"math"
	"slices"
	"strings"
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

func TestThePlainWordsAreAllowedFor(t *testing.T) {
	plain := make(picturenet.Meaning, picturenet.Size)
	plain[1] = 127
	photo := make(picturenet.Meaning, picturenet.Size)
	photo[1], photo[50] = 51, 116 // 0.4 like the plain words, more than usual
	for _, words := range []picturenet.Meaning{leaning(0, 0.2), leaning(0, 0.98)} {
		got, want := LikeWords("guitar", true, words, plain).Score(photo), picturenet.Likeness(words, photo)-0.058
		if math.Abs(got-want) > 0.005 {
			t.Errorf("scores %.3f, not %.3f", got, want)
		}
	}
}

// What a photo must score depends on the kind of words.
func TestEachKindOfWordsHasItsLimit(t *testing.T) {
	plain := make(picturenet.Meaning, picturenet.Size)
	plain[1] = 127
	words := leaning(0, 0.9) // usually like a photo by 0.286
	for _, c := range []struct {
		texts      string
		known      bool
		sure, near float64
		help       float64
		faces      int
	}{
		{"guitar|a dog|red car|water bottle|tree house|chairman|snowman", true, 0.35, 0.336, 0, 0},
		{"animal|the trees|Buildings|water and sky|a building near the water", true, 0.33, 0.336, 0, 0},
		{"man|a woman|MEN|people|my girls|the man and the woman", true, 0.34, 0.336, 0.03, 1},
		{"baby|a portrait|man with a guitar|woman in a red dress|people at the beach|man on a wheel", true, 0.35, 0.336, 0.02, 1},
		{"family|group of people|children|baby with parents", true, 0.35, 0.336, 0.02, 2},
		// Words that say nothing, and any the net does not know, keep to a strict limit.
		{"||?!|the|and of|nice|stuff|a photo of it|nice pictures", true, 0.36, 0.366, 0, 0},
		{"xyzzy|man xyzzy|animal", false, 0.36, 0.366, 0, 0},
	} {
		for text := range strings.SplitSeq(c.texts, "|") {
			w := LikeWords(text, c.known, words, plain)
			for _, pair := range [][2]float64{{w.Sure, c.sure}, {w.Near, c.near}, {w.FaceHelp, c.help}} {
				if math.Abs(pair[0]-pair[1]) > 0.002 {
					t.Errorf("%q: %.3f %.3f %.3f, not %+v", text, w.Sure, w.Near, w.FaceHelp, c)
					break
				}
			}
			if w.Faces != c.faces || w.Few != 4 {
				t.Errorf("%q: %d faces, %d few", text, w.Faces, w.Few)
			}
		}
	}
	if w := LikeWords("blorf", false, leaning(0, 0.99), plain); math.Abs(w.Sure-0.387) > 0.002 {
		t.Errorf("strange words like any photo need %.3f", w.Sure)
	}
}

func TestAFaceHelpsOnlyWordsAboutPeople(t *testing.T) {
	people, others := Wanted{Sure: 0.4, Near: 0.3, Few: 2, FaceHelp: 0.1, Faces: 2}, Wanted{Sure: 0.4, Near: 0.3, Few: 2}
	for _, c := range []struct {
		score          float64
		faces          int
		people, others bool
	}{{0.4, 0, true, true}, {0.39, 0, false, false}, {0.39, 1, false, false}, {0.39, 2, true, false}, {0.301, 9, true, false}, {0.29, 9, false, false}, {math.NaN(), 9, false, false}} {
		if people.Fits(c.score, c.faces) != c.people || others.Fits(c.score, c.faces) != c.others {
			t.Errorf("%+v", c)
		}
	}
	if !people.Close(0.3) || people.Close(0.299) || people.Close(math.NaN()) || LikePhoto(leaning(1)).Close(1) {
		t.Error("the closest photos start elsewhere")
	}
	// A face never counts against a photo, nor a better score.
	check := func(score, more float64, faces, others uint8) bool {
		return !people.Fits(score, int(faces)) || people.Fits(score+math.Abs(more), int(faces)+int(others))
	}
	if err := quick.Check(check, nil); err != nil {
		t.Error(err)
	}
}

// What people type at home is made of words the net knows. What it spells out
// is mostly nonsense.
func TestTheNetKnowsCommonWords(t *testing.T) {
	net, done, err := reader.words.use()
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	for text := range strings.SplitSeq("people|man|woman|baby|child|boy|girl|family|group of people|face|dog|cat|bird|horse|fish|food|cake|pizza|fruit|drink|coffee|beer|car|bicycle|motorcycle|boat|train|airplane|bus|house|building|kitchen|bed|chair|table|flower|tree|garden|swimming pool|beach|mountain|snow|sunset|water|toy|ball|football|guitar|christmas tree|dress|Man With A Guitar|grandma's cat|ice-cream, please!", "|") {
		if !net.words.Knows(text) {
			t.Errorf("%q is not known", text)
		}
	}
	for _, text := range []string{"xyzzy", "asdf", "qwerty", "blorf", "a dog and blorf", "", " ", "?!", "zzz", "aaaa", "1987", "photo 12", "x7f3", "\xff", "\x00", strings.Repeat("dog ", 600)} {
		if net.words.Knows(text) {
			t.Errorf("%q is known", text)
		}
	}
}

func TestPhotosAreComparedByLikenessAlone(t *testing.T) {
	check := func(a, b [picturenet.Size]int8, faces uint8) bool {
		x, y := picturenet.Meaning(a[:]), picturenet.Meaning(b[:])
		w := LikePhoto(x)
		like := picturenet.Likeness(x, y)
		return w.Score(y) == like && w.Fits(like, int(faces)) == (like >= 0.65) && w.Fits(w.Score(x), int(faces)) && !w.Close(like)
	}
	if err := quick.Check(check, nil); err != nil {
		t.Fatal(err)
	}
	if w := LikePhoto(leaning(1)); !w.Fits(0.65, 0) || w.Fits(0.649, 0) {
		t.Error("similar photos start elsewhere", w.Sure, w.Near)
	}
}

// With the real nets and a handful of pictures, words find what is there, and
// words that mean nothing find nothing.
func TestASmallLibraryCanBeSearched(t *testing.T) {
	library, faces := map[string]picturenet.Meaning{}, map[string]int{}
	for name, img := range map[string]image.Image{
		"red": drawings.Circle(color.RGBA{220, 30, 30, 255}, 300), "blue": drawings.Square(color.RGBA{30, 60, 210, 255}, 300),
		"sunset": drawings.Sunset(500, 300), "face": drawings.Face(400, 500, 260),
	} {
		sight := look(t, encode(t, "png", img))
		library[name], faces[name] = sight.Meaning, len(sight.Faces)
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
			if t.Logf("%-20s %-7s %.3f sure %.3f near %.3f", text, name, w.Score(library[name]), w.Sure, w.Near); w.Fits(w.Score(library[name]), faces[name]) || i < w.Few && w.Close(w.Score(library[name])) {
				shown = append(shown, name)
			}
		}
		return shown
	}
	for text, want := range map[string]string{"a red circle": "red", "a blue square": "blue", "sunset": "sunset", "sunset over the sea": "sunset", "a face": "face", "a person": "face"} {
		if got := search(text); len(got) == 0 || got[0] != want {
			t.Errorf("%q finds %v", text, got)
		}
	}
	for _, text := range []string{"xyzzy", "asdf", "blorf", "qwerty", "", "a photo of", "stuff", "nice"} {
		if got := search(text); len(got) != 0 {
			t.Errorf("%q finds %v", text, got)
		}
	}
}
