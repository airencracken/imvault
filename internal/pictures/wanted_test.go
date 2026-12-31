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
		got, want := LikeWords("guitar", true, words, Common{Plain: plain}).Score(photo, 0), picturenet.Likeness(words, photo)-0.058
		if math.Abs(got-want) > 0.005 {
			t.Errorf("scores %.3f, not %.3f", got, want)
		}
	}
}

// What a photo must score depends on the kind of words.
func TestEachKindOfWordsHasItsLimit(t *testing.T) {
	plain := make(picturenet.Meaning, picturenet.Size)
	plain[1] = 127
	common, names := Common{Plain: plain, words: map[string]picturenet.Meaning{}}, map[string]string{}
	for i, word := range commonWords() {
		common.words[word] = leaning(0, 0, float64(i+1)/20)
		names[string(common.words[word].Bytes())] = word
	}
	list := func(meanings []picturenet.Meaning) string {
		var words []string
		for _, m := range meanings {
			words = append(words, names[string(m.Bytes())])
		}
		return strings.Join(words, " ")
	}
	const things = "dog animal car food toy"
	words := leaning(0, 0.9) // usually like a photo by 0.286
	for _, c := range []struct {
		texts          string
		known          bool
		sure, near     float64
		help           float64
		faces          int
		things, others string
	}{
		{"guitar|a dog|red car|water bottle|tree house|chairman|snowman", true, 0.35, 0.336, 0, 0, "", ""},
		{"animal|the trees|Buildings|water and sky|a building near the water", true, 0.33, 0.336, 0, 0, "", ""},
		{"people|a person|HUMANS|adults", true, 0.31, 0.336, 0.03, 1, things, ""},
		{"man|a man|MEN|nice photo of the guys", true, 0.34, 0.336, 0.03, 1, things, "woman girl"},
		{"woman|my ladies|women", true, 0.34, 0.336, 0.03, 1, things, "man boy"},
		{"girl|girls", true, 0.34, 0.336, 0.03, 1, things, "man boy woman"},
		{"boy", true, 0.34, 0.336, 0.03, 1, things, "man woman girl"},
		{"boys", true, 0.34, 0.336, 0.03, 2, things, "man woman girl"},
		{"baby|a child|kid", true, 0.34, 0.336, 0.03, 1, things, "man woman"},
		{"children|kids and babies", true, 0.34, 0.336, 0.03, 2, things, "man woman"},
		// Nobody is held against somebody who was asked for as well.
		{"man and woman|a portrait|grandma|people and a man|man in a selfie", true, 0.34, 0.336, 0.03, 1, things, ""},
		{"family|group of people|a man with a baby and friends", true, 0.34, 0.336, 0.03, 2, things, ""},
		// Nor against a dog or a car in a phrase that may ask for one.
		{"man with a dog|woman in a red dress|people at the beach|man on a wheel|old man", true, 0.35, 0.336, 0.02, 1, "", ""},
		{"family dinner|kids on a boat", true, 0.35, 0.336, 0.02, 2, "", ""},
		// Words that say nothing, and any the net does not know, keep to a strict limit.
		{"||?!|the|and of|nice|stuff|a photo of it|nice pictures", true, 0.36, 0.366, 0, 0, "", ""},
		{"xyzzy|man xyzzy|animal|man", false, 0.36, 0.366, 0, 0, "", ""},
	} {
		for text := range strings.SplitSeq(c.texts, "|") {
			w := LikeWords(text, c.known, words, common)
			for _, pair := range [][2]float64{{w.Sure, c.sure}, {w.Near, c.near}, {w.FaceHelp, c.help}} {
				if math.Abs(pair[0]-pair[1]) > 0.002 {
					t.Errorf("%q: %.3f %.3f %.3f, not %+v", text, w.Sure, w.Near, w.FaceHelp, c)
					break
				}
			}
			if w.Faces != c.faces || w.Few != 4 {
				t.Errorf("%q: %d faces, %d few", text, w.Faces, w.Few)
			}
			if things, others := list(w.Things), list(w.Others); things != c.things || others != c.others {
				t.Errorf("%q is held against %q and %q", text, things, others)
			}
		}
	}
	if w := LikeWords("blorf", false, leaning(0, 0.99), common); math.Abs(w.Sure-0.387) > 0.002 {
		t.Errorf("strange words like any photo need %.3f", w.Sure)
	}
}

// A found face puts a photo of people before others that score alike.
func TestAFaceHelpsOnlyWordsAboutPeople(t *testing.T) {
	photo := leaning(0.4)
	people, others := Wanted{Meaning: leaning(1), FaceHelp: 0.1, Faces: 2}, Wanted{Meaning: leaning(1)}
	for faces, help := range []float64{0, 0, 0.1, 0.1} {
		for w, want := range map[*Wanted]float64{&people: 0.4 + help, &others: 0.4} {
			if got := w.Score(photo, faces); math.Abs(got-want) > 0.01 {
				t.Errorf("with %d faces a photo scores %.3f, not %.3f", faces, got, want)
			}
		}
	}
}

// A photo loses what it is more like a thing, and what it is short of being
// clearly more like the people asked for than like others.
func TestAPhotoOfSomethingElseScoresLess(t *testing.T) {
	w := Wanted{Meaning: leaning(1), Things: []picturenet.Meaning{leaning(0, 1), leaning(0, 0, 1)}, Others: []picturenet.Meaning{leaning(0, 0, 0, 1), leaning(0, 0, 0, 0, 1)}}
	for _, c := range []struct {
		photo picturenet.Meaning
		want  float64
	}{
		{leaning(0.4), 0.4},
		{leaning(0.4, 0.39, 0.39, 0.36, 0.36), 0.4},
		{leaning(0.4, 0.5), 0.3},
		{leaning(0.4, 0.45, 0.5), 0.3}, // only the likest counts
		{leaning(0.4, 0, 0, 0.4), 0.37},
		{leaning(0.4, 0, 0, 0.42, 0.5), 0.27},
		{leaning(0.4, 0.5, 0, 0.4), 0.27},
	} {
		if got := w.Score(c.photo, 0); math.Abs(got-c.want) > 0.012 {
			t.Errorf("scores %.3f, not %.3f", got, c.want)
		}
	}
	// Whatever a photo is like, being held against something never helps it,
	// and a face never hurts one that is shown. What scores under the limit,
	// here 0, is not held against anything, since nobody sees it.
	check := func(a [picturenet.Size]int8, faces, more uint8) bool {
		photo := picturenet.Meaning(a[:])
		bare, full := Wanted{Meaning: w.Meaning, FaceHelp: 0.03, Faces: 2}, w
		full.FaceHelp, full.Faces = 0.03, 2
		score := full.Score(photo, int(faces))
		return score <= bare.Score(photo, int(faces)) && (score < 0 || score <= full.Score(photo, int(faces)+int(more)))
	}
	if err := quick.Check(check, nil); err != nil {
		t.Error(err)
	}
}

func TestWhatIsShown(t *testing.T) {
	w := Wanted{Sure: 0.4, Near: 0.3, Few: 2}
	for score, want := range map[float64][2]bool{0.4: {true, true}, 0.399: {false, true}, 0.3: {false, true}, 0.299: {false, false}} {
		if got := [2]bool{w.Fits(score), w.Close(score)}; got != want {
			t.Errorf("%.3f: %v", score, got)
		}
	}
	if w.Fits(math.NaN()) || w.Close(math.NaN()) || LikePhoto(leaning(1)).Close(1) {
		t.Error("photos are shown without a score, or as close to a photo")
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
		return w.Score(y, int(faces)) == like && w.Fits(like) == (like >= 0.65) && w.Fits(w.Score(x, int(faces))) && !w.Close(like)
	}
	if err := quick.Check(check, nil); err != nil {
		t.Fatal(err)
	}
	if w := LikePhoto(leaning(1)); !w.Fits(0.65) || w.Fits(0.649) {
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
	score := func(w Wanted, name string) float64 { return w.Score(library[name], faces[name]) }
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
			if score(w, a) > score(w, b) {
				return -1
			}
			return 1
		})
		for i, name := range names {
			if t.Logf("%-20s %-7s %.3f sure %.3f near %.3f", text, name, score(w, name), w.Sure, w.Near); w.Fits(score(w, name)) || i < w.Few && w.Close(score(w, name)) {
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

// With the real nets, a drawn face comes before drawn things for every word
// about one person, and each is held against what those words really mean.
func TestPeopleComeBeforeThings(t *testing.T) {
	face := look(t, encode(t, "png", drawings.Face(400, 500, 260)))
	if len(face.Faces) != 1 {
		t.Fatal(len(face.Faces), "faces")
	}
	things := []Sight{
		look(t, encode(t, "png", drawings.Circle(color.RGBA{220, 30, 30, 255}, 300))),
		look(t, encode(t, "png", drawings.Square(color.RGBA{30, 60, 210, 255}, 300))),
		look(t, encode(t, "png", drawings.Sunset(500, 300))),
	}
	for _, text := range []string{"person", "people", "man", "woman", "boy", "girl", "child", "face"} {
		w, err := reader.Words(text)
		if err != nil {
			t.Fatal(err)
		}
		for i, thing := range things {
			if best, other := w.Score(face.Meaning, 1), w.Score(thing.Meaning, len(thing.Faces)); best <= other {
				t.Errorf("%q: thing %d scores %.3f, and the face %.3f", text, i, other, best)
			}
		}
	}
	net, done, err := reader.words.use()
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	for _, word := range commonWords() {
		want, err := net.words.Read("a photo of " + word)
		if err != nil || !slices.Equal(net.common.words[word], want) {
			t.Errorf("%q means something else (%v)", word, err)
		}
	}
}

func BenchmarkScore(b *testing.B) {
	photo := leaning(0.4, 0.1)
	w := LikeWords("boy", true, leaning(1), Common{Plain: leaning(0, 1), words: map[string]picturenet.Meaning{
		"dog": photo, "animal": photo, "car": photo, "food": photo, "toy": photo, "man": photo, "woman": photo, "girl": photo,
	}})
	for b.Loop() {
		w.Score(photo, 1)
	}
}

func BenchmarkLoadingWords(b *testing.B) {
	for b.Loop() {
		if _, err := loadEars(); err != nil {
			b.Fatal(err)
		}
	}
}
