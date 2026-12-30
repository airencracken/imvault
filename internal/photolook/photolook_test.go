// SPDX-License-Identifier: AGPL-3.0-or-later

package photolook

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math/bits"
	"math/rand/v2"
	"slices"
	"testing"
	"testing/quick"

	"github.com/disintegration/imaging"
)

// scene draws a made-up photo: a soft sky and hard-edged shapes.
func scene(seed uint64, w, h int) *image.NRGBA {
	rng := rand.New(rand.NewPCG(seed, 7))
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	top, bottom := 120+rng.IntN(120), rng.IntN(100)
	for y := range h {
		for x := range w {
			v := uint8(top + (bottom-top)*y/h)
			img.SetNRGBA(x, y, color.NRGBA{v, v, uint8(min(255, int(v)+20)), 255})
		}
	}
	for range 40 {
		x, y := rng.IntN(w), rng.IntN(h)
		c := color.NRGBA{uint8(rng.IntN(256)), uint8(rng.IntN(256)), uint8(rng.IntN(256)), 255}
		draw.Draw(img, image.Rect(x, y, x+w/20+rng.IntN(w/4), y+h/20+rng.IntN(h/4)), image.NewUniform(c), image.Point{}, draw.Src)
	}
	return img
}

func encoded(t testing.TB, img image.Image, quality int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func measured(t testing.TB, img image.Image) Look {
	t.Helper()
	look, err := Measure(encoded(t, img, 85))
	if err != nil {
		t.Fatal(err)
	}
	return look
}

func shape(img image.Image) float64 {
	return float64(img.Bounds().Dx()) / float64(img.Bounds().Dy())
}

func TestCopiesLookTheSameAndOtherPhotosDoNot(t *testing.T) {
	t.Parallel()
	const scenes = 12
	var looks []Look
	for seed := range uint64(scenes) {
		photo := scene(seed, 1200, 900)
		look := measured(t, photo)
		looks = append(looks, look)
		for name, other := range map[string]image.Image{
			"smaller":     imaging.Resize(photo, 500, 0, imaging.Lanczos),
			"saved again": imaging.Clone(mustDecode(t, encoded(t, photo, 25))),
			"gray":        imaging.Grayscale(photo),
			"brighter":    imaging.AdjustBrightness(photo, 8),
		} {
			if !Same(look, measured(t, other), shape(photo), shape(other)) {
				t.Errorf("scene %d, %s: the copy was not recognized", seed, name)
			}
		}
		if turned := imaging.Rotate180(photo); Same(look, measured(t, turned), shape(photo), shape(turned)) {
			t.Errorf("scene %d: an upside-down copy matched", seed)
		}
		if Same(look, look, 4.0/3, 3.0/4) || Same(look, look, 0, 0) || Same(look, look, 4.0/3, 4.0/3*1.07) {
			t.Errorf("scene %d: matched in another shape", seed)
		}
	}
	for i := range looks {
		for j := range i {
			if Same(looks[i], looks[j], 4.0/3, 4.0/3) {
				t.Errorf("scenes %d and %d look the same", i, j)
			}
		}
	}
}

func mustDecode(t testing.TB, raw []byte) image.Image {
	t.Helper()
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// The grid must agree as well as the hash: one alone finds false copies in a
// large library.
func TestSameNeedsHashAndGrid(t *testing.T) {
	t.Parallel()
	look := measured(t, scene(1, 800, 600))
	near, far := look, look
	near.Hash ^= 1<<10 - 1
	far.Hash ^= 1<<12 - 1
	if !Same(look, near, 1, 1) || Same(look, far, 1, 1) {
		t.Fatal("the hash limit moved")
	}
	other := look
	other.Grid = slices.Clone(look.Grid)
	slices.Reverse(other.Grid)
	if Same(look, other, 1, 1) {
		t.Fatal("photos with different grids matched")
	}
	other.Grid = nil
	if Same(look, other, 1, 1) {
		t.Fatal("a missing grid matched")
	}
	other = look
	other.Comparable = false
	if Same(look, other, 1, 1) || Same(other, look, 1, 1) {
		t.Fatal("a blank picture matched")
	}
}

func smeared(img image.Image, n int, upright bool) image.Image {
	if upright {
		return imaging.Rotate90(smeared(imaging.Rotate270(img), n, false))
	}
	src, out := imaging.Clone(img), imaging.Clone(img)
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	for y := range h {
		for x := range w {
			for c := range 3 {
				sum := 0
				for k := range n {
					sum += int(src.Pix[y*src.Stride+min(w-1, x+k)*4+c])
				}
				out.Pix[y*out.Stride+x*4+c] = uint8(sum / n)
			}
		}
	}
	return out
}

func TestBlurryFindsBlurAndShakeButNotLowContrast(t *testing.T) {
	t.Parallel()
	photo := scene(3, 1600, 1200)
	half := imaging.Paste(imaging.Blur(photo, 6), imaging.CropAnchor(photo, 700, 600, imaging.Center), image.Pt(450, 300))
	for _, tc := range []struct {
		name string
		img  image.Image
		want bool
	}{
		{"sharp", photo, false},
		{"foggy", imaging.AdjustContrast(photo, -55), false},
		{"dark", imaging.AdjustGamma(photo, .6), false},
		{"sharp in the middle", half, false},
		{"out of focus", imaging.Blur(photo, 5), true},
		{"shaken sideways", smeared(photo, 16, false), true},
		{"shaken up and down", smeared(photo, 16, true), true},
	} {
		look := measured(t, tc.img)
		if !look.Judged || look.Blurry() != tc.want {
			t.Errorf("%s: judged %v, sharpness %.2f, blurry %v", tc.name, look.Judged, look.Sharp, look.Blurry())
		}
	}
}

func TestSharpnessIsNotJudgedWhereItMeansNothing(t *testing.T) {
	t.Parallel()
	small := imaging.Blur(scene(3, 600, 450), 5)
	soft := imaging.Blur(scene(3, 1000, 700), 5)
	clear := imaging.Clone(soft)
	clear.SetNRGBA(0, 0, color.NRGBA{})
	var see bytes.Buffer
	if err := png.Encode(&see, clear); err != nil {
		t.Fatal(err)
	}
	look, err := Measure(see.Bytes())
	if err != nil || look.Judged || !look.Comparable {
		t.Errorf("see-through picture: %+v %v", look, err)
	}
	if look := measured(t, small); look.Judged || !look.Comparable {
		t.Errorf("small picture: %+v", look)
	}
	blank := image.NewNRGBA(image.Rect(0, 0, 900, 900))
	draw.Draw(blank, blank.Bounds(), image.NewUniform(color.Gray{200}), image.Point{}, draw.Src)
	if look := measured(t, blank); look.Judged || look.Comparable || look.Blurry() || look.Grid != nil {
		t.Errorf("blank picture: %+v", look)
	}
	slope := image.NewGray(image.Rect(0, 0, 900, 900))
	for i := range slope.Pix {
		slope.Pix[i] = uint8(i % 900 * 255 / 900)
	}
	if look := measured(t, slope); look.Judged || !look.Comparable {
		t.Errorf("a picture without edges: %+v", look)
	}
}

// A see-through picture is compared as it shows on a white page.
func TestTransparencyShowsWhite(t *testing.T) {
	t.Parallel()
	clear := scene(5, 700, 500)
	white := imaging.Clone(clear)
	for y := range 200 {
		for x := range 700 {
			clear.SetNRGBA(x, y, color.NRGBA{0, 0, 0, 0})
			white.SetNRGBA(x, y, color.NRGBA{255, 255, 255, 255})
		}
	}
	a, b := measure(clear), measure(white)
	if a.Hash != b.Hash || !slices.Equal(a.Grid, b.Grid) {
		t.Fatal("see-through parts did not count as white")
	}
}

func TestMeasureRefusesWhatIsNotAPicture(t *testing.T) {
	t.Parallel()
	good := encoded(t, scene(1, 300, 200), 80)
	var wide bytes.Buffer
	if err := png.Encode(&wide, image.NewGray(image.Rect(0, 0, maxPreview+1, 1))); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{
		"nothing": nil, "text": []byte("<svg onload=alert(1)>"), "cut short": good[:len(good)/3], "too wide": wide.Bytes(),
	} {
		if look, err := Measure(raw); !errors.Is(err, ErrUnreadable) || look.Comparable || look.Judged {
			t.Errorf("%s: %+v %v", name, look, err)
		}
	}
	for _, size := range [][2]int{{1, 1}, {1, 900}, {900, 1}, {31, 700}, {700, 31}} {
		if look := measure(scene2(size[0], size[1])); look.Judged {
			t.Errorf("%v: judged", size)
		}
	}
}

func scene2(w, h int) image.Image {
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = uint8(i * 37)
	}
	return img
}

func FuzzMeasure(f *testing.F) {
	f.Add(encoded(f, scene(1, 64, 48), 60))
	f.Add([]byte("\x89PNG\r\n\x1a\n"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		look, err := Measure(raw)
		if err != nil && (look.Comparable || look.Judged) {
			t.Fatal("an unreadable picture was measured")
		}
		if look.Sharp < 0 || look.Sharp > 1 || look.Comparable != (len(look.Grid) == GridSize) {
			t.Fatalf("%+v", look)
		}
	})
}

// Nearby must find exactly the pairs that comparing everything finds.
func TestNearbyFindsEveryPair(t *testing.T) {
	t.Parallel()
	check := func(seed uint64, count uint8) bool {
		rng := rand.New(rand.NewPCG(seed, 1))
		hashes := make([]uint64, count)
		for i := range hashes {
			hashes[i] = rng.Uint64()
			if i > 0 && rng.IntN(2) == 0 {
				// Near an earlier one, or just too far away. Few enough
				// share an origin that no list fills up.
				hashes[i] = hashes[rng.IntN(i)]
				for range rng.IntN(14) {
					hashes[i] ^= 1 << rng.IntN(64)
				}
			}
		}
		found := Nearby(hashes)
		for i := range hashes {
			var want []int32
			for j := range hashes {
				if i != j && bits.OnesCount64(hashes[i]^hashes[j]) <= maxHashDistance {
					want = append(want, int32(j))
				}
			}
			slices.Sort(found[i])
			if len(want) < MaxNearby && !slices.Equal(found[i], want) {
				t.Logf("seed %d, place %d: found %v, want %v", seed, i, found[i], want)
				return false
			}
		}
		return true
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 200}); err != nil {
		t.Fatal(err)
	}
}

func TestNearbyBoundsWhatItKeeps(t *testing.T) {
	t.Parallel()
	for _, near := range Nearby(make([]uint64, 5000)) {
		if len(near) != MaxNearby {
			t.Fatal("kept", len(near))
		}
	}
	if len(Nearby(nil)) != 0 {
		t.Fatal("found something among nothing")
	}
}

func BenchmarkMeasure(b *testing.B) {
	raw := encoded(b, scene(1, 1600, 1200), 82)
	for b.Loop() {
		if _, err := Measure(raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkNearby50000(b *testing.B) {
	rng := rand.New(rand.NewPCG(1, 1))
	hashes := make([]uint64, 50_000)
	for i := range hashes {
		hashes[i] = rng.Uint64()
	}
	for b.Loop() {
		Nearby(hashes)
	}
}
