// SPDX-License-Identifier: AGPL-3.0-or-later

package pictures

import (
	"regexp"
	"strings"

	"imvault/internal/picturenet"
)

// The net puts photos in a good order for almost any word, but how high they
// score depends on the word. "Man" scores no photo as high as "guitar" scores
// a guitar, and "xyzzy" is a little like everything. So the net ranks, and
// plain rules decide where to stop: whether the net knows the words at all,
// whether they name something found in many photos, and, for people, whether
// a face was found.
//
// None of it is worked out from other photos in the library, so a search is as
// good among five photos, and says nothing about photos a member cannot see.
// The numbers were set on photos with known contents; see docs/library.md.
const (
	// plainUsual is how alike a photo and the plain words usually are.
	plainUsual = 0.342
	// Words as near the plain ones as p are usually like a photo by
	// usualSlope*p + usualStart.
	usualSlope = 0.34
	usualStart = -0.02

	// Photos that score this much are shown, by the kind of words.
	knownSure  = 0.35
	broadSure  = 0.33
	peopleSure = 0.34
	// A found face lowers that for words about people: by more for words that
	// fit anybody than for a baby or a portrait.
	peopleFace = 0.03
	personFace = 0.02
	// The best few are shown even below it, this far beyond what is usual.
	knownNear = 0.05
	few       = 4

	// Words the net does not know must score this much, and be this far
	// beyond what is usual for them.
	strangeSure   = 0.36
	strangeBeyond = 0.07
	strangeNear   = 0.08

	// fitsPhoto is how alike two photos must be to be shown as similar.
	// Allowing for what is usual found no more here.
	fitsPhoto = 0.65
)

// plainWords describe no photo in particular.
var plainWords = []string{
	"a photo of", "a photo", "a picture", "an image", "a photo of something", "a photo of a thing", "a photo of it",
	"a photo of this", "a photo of some things", "a photo of a place", "a photo of an object", "a snapshot", "a photograph",
}

func setOf(words string) map[string]bool {
	set := map[string]bool{}
	for word := range strings.FieldsSeq(words) {
		set[word] = true
	}
	return set
}

var (
	// anybody are words that fit most people.
	anybody = setOf(`people person persons human humans man men woman women guy guys lady ladies gentleman adult
		adults girl girls`)
	// somebody are narrower words for one person or a face, and several are
	// for more than one, where one face says little.
	somebody = setOf(`child kid boy baby toddler teenager mother father mom mum dad grandma grandpa grandmother
		grandfather son daughter brother sister aunt uncle husband wife bride groom face faces portrait portraits
		selfie selfies smile smiling`)
	several = setOf(`children kids boys babies toddlers teenagers family families couple couples crowd crowds group
		groups friends team parents grandparents siblings`)
	// broad words name what is in many photos without being what they are of.
	// Each was kept because a lower limit found mostly right photos for it.
	broad = setOf(`animal animals building buildings architecture plant plants tree trees leaf leaves sky water food
		furniture room rooms art clothing clothes sport sports wheel wheels door doors`)
	// joining words say nothing alone, and vague ones nothing about a photo.
	joining = setOf(`a an the of in on at with and or my our your his her their some any by to from for near is this
		that`)
	vague = setOf(`photo photos picture pictures image images pic pics snapshot stuff thing things something anything
		everything nice good great best cool it`)
)

var plainWord = regexp.MustCompile(`\p{L}+|\p{N}+`)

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
	// FaceHelp is how much less than Sure is enough for a photo that at least
	// Faces faces were found in. Without any, a photo is judged as others are:
	// people who turn away have no face to find.
	FaceHelp float64
	Faces    int
}

// LikeWords is for photos that show what text says. Known reports whether the
// net knows its words.
func LikeWords(text string, known bool, words, plain picturenet.Meaning) Wanted {
	usual := usualSlope*picturenet.Likeness(words, plain) + usualStart
	w := Wanted{Meaning: words, Plain: plain, Few: few, Near: usual + knownNear}
	telling, all := 0, map[string]int{}
	for _, word := range plainWord.FindAllString(strings.ToLower(text), -1) {
		if joining[word] || vague[word] {
			continue
		}
		telling++
		for name, set := range map[string]map[string]bool{"anybody": anybody, "somebody": somebody, "several": several, "broad": broad} {
			if set[word] {
				all[name]++
			}
		}
	}
	switch people := all["anybody"] + all["somebody"] + all["several"]; {
	case !known || telling == 0:
		w.Sure, w.Near = max(strangeSure, usual+strangeBeyond), usual+strangeNear
	case all["anybody"] == telling:
		w.Sure, w.FaceHelp, w.Faces = peopleSure, peopleFace, 1
	case people > 0:
		w.Sure, w.FaceHelp, w.Faces = knownSure, personFace, 1
		if all["several"] > 0 {
			w.Faces = 2
		}
	case all["broad"] == telling:
		w.Sure = broadSure
	default:
		w.Sure = knownSure
	}
	return w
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

// Fits reports whether a photo with this score and this many faces is shown
// however many others are.
func (w Wanted) Fits(score float64, faces int) bool {
	return score >= w.Sure || w.FaceHelp > 0 && faces >= w.Faces && score >= w.Sure-w.FaceHelp
}

// Close reports whether a photo with this score is shown if it is among the
// best few.
func (w Wanted) Close(score float64) bool { return w.Few > 0 && score >= w.Near }
