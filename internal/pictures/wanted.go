// SPDX-License-Identifier: AGPL-3.0-or-later

package pictures

import "imvault/internal/picturenet"

// How alike words and photos usually are depends on both. "Mountains" is less
// like any photo, even one of mountains, than "xyzzy" is like most, and some
// photos are a little like everything. So a photo is judged by how far it goes
// beyond what is usual for it and for the words. Both are worked out from
// words that describe nothing, never from other photos: a search is as good in
// a library of five, and says nothing about photos a member cannot see. The
// numbers were set on photos with known contents; see docs/library.md.
const (
	// plainUsual is how alike a photo and the plain words usually are.
	plainUsual = 0.342
	// Words as near the plain ones as p are usually like a photo by
	// usualSlope*p + usualStart.
	usualSlope = 0.34
	usualStart = -0.02

	// Every photo that scores sureLike is shown if that is also sureBeyond
	// more than usual for the words. When few do, the best few are shown if
	// they are nearBeyond more than usual.
	sureLike   = 0.36
	sureBeyond = 0.07
	nearBeyond = 0.08
	few        = 4

	// fitsPhoto is how alike two photos must be to be shown as similar.
	// Allowing for what is usual found no more here.
	fitsPhoto = 0.65
)

// plainWords describe no photo in particular.
var plainWords = []string{
	"a photo of", "a photo", "a picture", "an image", "a photo of something", "a photo of a thing", "a photo of it",
	"a photo of this", "a photo of some things", "a photo of a place", "a photo of an object", "a snapshot", "a photograph",
}

// Wanted says which photos to show.
type Wanted struct {
	Meaning picturenet.Meaning
	// Plain is what words mean that describe nothing. It is not set when
	// photos are compared with a photo.
	Plain picturenet.Meaning
	// Every photo that scores at least Sure is shown, and the best Few photos
	// if they score at least Near.
	Sure, Near float64
	Few        int
}

// LikeWords is for photos that show what words say.
func LikeWords(words, plain picturenet.Meaning) Wanted {
	usual := usualSlope*picturenet.Likeness(words, plain) + usualStart
	return Wanted{Meaning: words, Plain: plain, Sure: max(sureLike, usual+sureBeyond), Near: usual + nearBeyond, Few: few}
}

// LikePhoto is for photos similar to one.
func LikePhoto(photo picturenet.Meaning) Wanted {
	return Wanted{Meaning: photo, Sure: fitsPhoto, Near: fitsPhoto}
}

// Score is how well a photo fits. Only scores for the same Wanted compare.
func (w Wanted) Score(photo picturenet.Meaning) float64 {
	like := picturenet.Likeness(w.Meaning, photo)
	if w.Plain != nil {
		like -= picturenet.Likeness(w.Plain, photo) - plainUsual
	}
	return like
}

// Shows reports whether to show a photo with this score that this many others
// come before.
func (w Wanted) Shows(score float64, before int) bool {
	return score >= w.Sure || before < w.Few && score >= w.Near
}
