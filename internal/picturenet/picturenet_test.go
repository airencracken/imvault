// SPDX-License-Identifier: AGPL-3.0-or-later

package picturenet

import (
	"context"
	"errors"
	"image"
	"image/color"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/quick"
	"unicode/utf8"
)

// shape names the tables of the picture half in order, so these tests can make
// up weights and need none of the real ones.
func shape(packed func(rows, columns int), plain func(n int)) {
	block := func() {
		plain(2 * width)
		for range 4 {
			packed(width, width)
			plain(width)
		}
		plain(2 * width)
		packed(inner, width)
		plain(inner)
		packed(width, inner)
		plain(width)
	}
	packed(width, patchSize)
	plain(width)
	packed(patches+1, width)
	plain(2 * width)
	for range imageDepth {
		block()
	}
	plain(2 * width)
	packed(Size, width)
}

func pictureWeights(value func() float32) []byte {
	out := Header()
	row := func(n int) []float32 {
		v := make([]float32, n)
		for i := range v {
			v[i] = value()
		}
		return v
	}
	shape(func(rows, columns int) { out = Pack(out, row(rows*columns), columns) }, func(n int) { out = PackPlain(out, row(n)) })
	return out
}

func randomWeights(seed uint64) []byte {
	rng := rand.New(rand.NewPCG(seed, 1))
	return pictureWeights(func() float32 { return float32(rng.NormFloat64()) / 16 })
}

func faceTestWeights(value func() float32) []byte {
	n := 16*3*9 + 16
	for _, l := range FaceLayers() {
		n += l[0]*l[1] + l[1] + 9*l[1] + l[1]
	}
	v := make([]float32, n)
	for i := range v {
		v[i] = value()
	}
	return PackPlain(Header(), v)
}

func TestDamagedWeightsAreRefused(t *testing.T) {
	good := randomWeights(1)
	if _, err := NewPictures(good); err != nil {
		t.Fatal(err)
	}
	face := faceTestWeights(func() float32 { return 0 })
	if _, err := NewFaces(face); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string][]byte{
		"nothing": nil, "half": good[:len(good)/2], "one byte short": good[:len(good)-1],
		"one byte more": append(slices.Clone(good), 0), "another format": append([]byte("picturenet 2\n"), good[len(formatName):]...), "another net": face,
	} {
		if _, err := NewPictures(bad); !errors.Is(err, ErrWeights) {
			t.Errorf("pictures from %s: %v", name, err)
		}
		if _, err := NewWords(bad, ""); !errors.Is(err, ErrWeights) {
			t.Errorf("words from %s: %v", name, err)
		}
		if name != "another net" {
			if _, err := NewFaces(bad); !errors.Is(err, ErrWeights) {
				t.Errorf("faces from %s: %v", name, err)
			}
		}
	}
	for name, merges := range map[string]string{"no merges": "", "a line without a pair": strings.Repeat("a b\n", mergeCount-1) + "ab\n", "too few": "a b\n"} {
		if err := new(Words).readMerges(merges); !errors.Is(err, ErrWeights) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Storing a table loses at most half a step of each row.
func TestPackingLosesLittle(t *testing.T) {
	check := func(seed uint64, wide uint8) bool {
		columns := int(wide)%20 + 1
		rng := rand.New(rand.NewPCG(seed, 2))
		values := make([]float32, 3*columns)
		for i := range values {
			values[i] = float32(rng.NormFloat64() * math.Exp(4*rng.NormFloat64()))
		}
		clear(values[:columns]) // a row of zeros stays one
		r := &reader{data: Pack(nil, values, columns)}
		got := r.table(3, columns)
		for i, v := range values {
			row := values[i/columns*columns:][:columns]
			most := max(slices.Max(row), -slices.Min(row))
			if math.Abs(float64(got[i]-v)) > float64(most)/254*1.001 {
				return false
			}
		}
		return r.finish("test") == nil
	}
	if err := quick.Check(check, nil); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Error("an uneven table was packed")
		}
	}()
	Pack(nil, make([]float32, 5), 2)
}

func TestAverageCountsEachMeaningTheSame(t *testing.T) {
	one, two := make(Meaning, Size), make(Meaning, Size)
	one[0], two[1] = 127, 3 // one is written larger, but both only point
	both, err := Average([]Meaning{one, two})
	if err != nil || both[0] != 127 || both[1] != 127 || math.Abs(Likeness(both, one)-Likeness(both, two)) > 1e-9 {
		t.Fatal(both[:3], err)
	}
	if same, err := Average([]Meaning{two}); err != nil || math.Abs(Likeness(same, two)-1) > 1e-9 {
		t.Error("the average of one", err)
	}
	opposite := make(Meaning, Size)
	opposite[0] = -127
	for name, bad := range map[string][]Meaning{"none": nil, "short": {one, one[:9]}, "long": {one, append(slices.Clone(one), 0)}, "empty": {one, make(Meaning, Size)}, "opposites": {one, opposite}} {
		if got, err := Average(bad); !errors.Is(err, ErrNoResult) || got != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLikeness(t *testing.T) {
	check := func(a, b [Size]int8) bool {
		x, y := Meaning(a[:]), Meaning(b[:])
		like := Likeness(x, y)
		back, ok := MeaningOf(x.Bytes())
		return like == Likeness(y, x) && math.Abs(like) <= 1.000001 && math.Abs(Likeness(x, x)-1) < 1e-9 && ok && slices.Equal(back, x)
	}
	if err := quick.Check(check, nil); err != nil {
		t.Fatal(err)
	}
	most := make(Meaning, Size)
	least := make(Meaning, Size)
	for i := range most {
		most[i], least[i] = math.MaxInt8, math.MinInt8
	}
	if got := Likeness(most, least); math.Abs(got+1) > 1e-9 {
		t.Error("opposites are", got)
	}
	if Likeness(most, most[:9]) != 0 || Likeness(most, make(Meaning, Size)) != 0 || Likeness(nil, nil) != 0 {
		t.Error("what cannot be compared is alike")
	}
	for name, stored := range map[string][]byte{"nothing": nil, "short": make([]byte, Size-1), "long": make([]byte, Size+1), "all zero": make([]byte, Size)} {
		if _, ok := MeaningOf(stored); ok {
			t.Errorf("%s was read as a meaning", name)
		}
	}
	for name, values := range map[string][]float32{"zeros": make([]float32, 4), "not a number": {1, float32(math.NaN())}, "without end": {1, float32(math.Inf(1))}} {
		if m, err := newMeaning(values); !errors.Is(err, ErrNoResult) {
			t.Errorf("%s: %v %v", name, m, err)
		}
	}
}

func TestGeluFollowsItsFormula(t *testing.T) {
	x := []float32{-100, -12, -8, -7.9999, -3, -0.75, 0, 0.3, 1, 7.9999, 8, 100}
	want := make([]float64, len(x))
	for i, v := range x {
		want[i] = float64(v) * 0.5 * (1 + math.Erf(float64(v)/math.Sqrt2))
	}
	gelu(x)
	for i := range x {
		if math.Abs(float64(x[i])-want[i]) > 1e-5 {
			t.Errorf("value %d is %v, not %v", i, x[i], want[i])
		}
	}
	odd := []float32{float32(math.NaN())}
	if gelu(odd); odd[0] != 0 {
		t.Error("what is not a number stays", odd[0])
	}
}

type endless struct{ image.Rectangle }

func (endless) ColorModel() color.Model   { return color.RGBAModel }
func (e endless) Bounds() image.Rectangle { return e.Rectangle }
func (endless) At(x, y int) color.Color   { return color.RGBA{uint8(x), uint8(y), uint8(x ^ y), 255} }

func TestOddPictures(t *testing.T) {
	net, err := NewPictures(randomWeights(3))
	if err != nil {
		t.Fatal(err)
	}
	faces, err := NewFaces(faceTestWeights(func() float32 { return 0.01 }))
	if err != nil {
		t.Fatal(err)
	}
	for name, img := range map[string]image.Image{
		"one pixel":     endless{image.Rect(0, 0, 1, 1)},
		"a tall line":   endless{image.Rect(0, 0, 1, 9000)},
		"a wide strip":  endless{image.Rect(0, 0, 9000, 3)},
		"off the start": endless{image.Rect(-50, 70, 200, 300)},
		"clear glass":   image.NewNRGBA(image.Rect(0, 0, 60, 40)),
	} {
		if m, err := net.Read(t.Context(), img); err != nil || len(m) != Size {
			t.Errorf("%s: %d numbers, %v", name, len(m), err)
		}
		found, err := faces.Find(t.Context(), img, 0.1)
		if err != nil {
			t.Errorf("faces in %s: %v", name, err)
		}
		checkFaces(t, name, found, 0.1)
	}
	if _, err := net.Read(t.Context(), image.NewNRGBA(image.Rectangle{})); !errors.Is(err, ErrNoResult) {
		t.Error("an empty picture", err)
	}
	if _, err := faces.Find(t.Context(), image.NewNRGBA(image.Rectangle{}), 0.5); !errors.Is(err, ErrNoResult) {
		t.Error("faces in an empty picture", err)
	}
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := net.Read(stopped, endless{image.Rect(0, 0, 9, 9)}); !errors.Is(err, context.Canceled) {
		t.Error("reading went on after it was stopped", err)
	}
	if _, err := faces.Find(stopped, endless{image.Rect(0, 0, 9, 9)}, 0.5); !errors.Is(err, context.Canceled) {
		t.Error("looking for faces went on after it was stopped", err)
	}
}

// checkFaces wants places inside the picture, surest first, each its own.
func checkFaces(t *testing.T, name string, found []Face, sure float32) {
	t.Helper()
	if len(found) > MostFaces {
		t.Errorf("%s has %d faces", name, len(found))
	}
	for i, f := range found {
		if !(f.X >= 0 && f.Y >= 0 && f.Width > 0 && f.Height > 0 && f.X+f.Width <= 1.0001 && f.Y+f.Height <= 1.0001 && f.Sure >= sure && f.Sure <= 1) {
			t.Errorf("%s: face %d is %+v", name, i, f)
		}
		if i > 0 && f.Sure > found[i-1].Sure {
			t.Errorf("%s: face %d is surer than the one before", name, i)
		}
	}
}

// Whatever a net says, places stay places.
func TestFacesFromNonsense(t *testing.T) {
	odd := []float32{float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)), 1e30, -1e30, 0, 3}
	for seed := range uint64(30) {
		rng := rand.New(rand.NewPCG(seed, 4))
		l := level{look: newPlanes(1, 8, 8), thing: newPlanes(1, 8, 8), box: newPlanes(4, 8, 8), step: 8}
		for _, p := range []planes{l.look, l.thing, l.box} {
			for i := range p.values {
				if p.values[i] = float32(4 * rng.NormFloat64()); rng.IntN(4) == 0 {
					p.values[i] = odd[rng.IntN(len(odd))]
				}
			}
		}
		found := distinct(l.faces(0.5), 60, 50)
		checkFaces(t, "nonsense", found, 0.5)
	}
	many := make([]Face, 3*MostFaces)
	for i := range many {
		many[i] = Face{float32(i%60) * 10, float32(i/60) * 10, 9, 9, 0.9}
	}
	if got := distinct(many, 600, 600); len(got) != MostFaces {
		t.Error("kept", len(got))
	}
	near := []Face{{10, 10, 20, 20, .8}, {11, 11, 20, 20, .9}, {40, 10, 20, 20, .7}}
	if got := distinct(near, 100, 100); len(got) != 2 || got[0] != (Face{.11, .11, .2, .2, .9}) {
		t.Error("the surer of two finds should stay", got)
	}
}

// words has the real rules for splitting but only a few merges.
func testWords(t testing.TB) *Words {
	t.Helper()
	w := &Words{}
	merges := "d o\ndo g</w>\nc a\nca t</w>\n"
	// The rest never apply: no byte is written with these letters.
	var rest strings.Builder
	for i := range mergeCount - 4 {
		rest.WriteString("\u2500" + strings.Repeat("\u2501", i%50) + " " + strings.Repeat("\u2502", i/50+1) + "\n")
	}
	if err := w.readMerges(merges + rest.String()); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestSplitting(t *testing.T) {
	w := testWords(t)
	for text, want := range map[string][]int{
		"":              {startToken, endToken},
		" \t\n ":        {startToken, endToken},
		"dog":           {startToken, 513, endToken},
		"DOG  cat\n":    {startToken, 513, 515, endToken},
		"\xff\xfedog":   {startToken, 513, endToken},
		"<|endoftext|>": nil, // read as plain text
	} {
		got := w.split(text)
		if want != nil && !slices.Equal(got, want) {
			t.Errorf("%q splits into %v, not %v", text, got, want)
		}
		checkSplit(t, text, got)
	}
}

// checkSplit wants one start, one end and nothing that could pass for them.
func checkSplit(t testing.TB, text string, got []int) {
	t.Helper()
	if len(got) < 2 || len(got) > mostTokens || got[0] != startToken || got[len(got)-1] != endToken {
		t.Fatalf("%.60q splits into %v", text, got)
	}
	for _, id := range got[1 : len(got)-1] {
		if id < 0 || id >= startToken {
			t.Fatalf("%.60q has part %d", text, id)
		}
	}
}

func FuzzSplitting(f *testing.F) {
	w := testWords(f)
	for _, s := range []string{"", "it's a dog", "<|startoftext|>", strings.Repeat("a", 5000), strings.Repeat("\u6771", 900), "\xc3\x28", "I\u0307\u0130", "e\u0301"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		got := w.split(text)
		checkSplit(t, text, got)
		if utf8.ValidString(text) && len(text) < maxText && !slices.Equal(got, w.split("  "+text+"\n")) {
			t.Fatalf("space around %q matters", text)
		}
	})
}
