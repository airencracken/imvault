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
// and whether they name something found in many photos.
//
// Words about people need more help. To the net a glove or a dog is a little
// like a man, and a woman more so. So a found face raises the score, and a
// photo loses what it is more like something else: an animal, a thing, or, for
// words such as "man", the other people it could be.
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
	peopleSure = 0.31 // people, whoever they are
	personSure = 0.34 // a man, a child or a family
	// A found face adds this for words about people: less for a phrase, which
	// asks for something else as well.
	personFace = 0.03
	phraseFace = 0.02
	// A photo must be this much more like a man than like a woman, or loses
	// the rest, when the search is for a man.
	otherPerson = 0.03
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
	// people are words for one person or a face, and several are for more
	// than one, where one face says little.
	people = setOf(`people person persons human humans adult adults man men woman women guy guys lady ladies gentleman
		girl girls child kid boy baby toddler teenager mother father mom mum dad grandma grandpa grandmother
		grandfather son daughter brother sister aunt uncle husband wife bride groom face faces portrait portraits
		selfie selfies smile smiling`)
	several = setOf(`children kids boys babies toddlers teenagers family families couple couples crowd crowds group
		groups friends team parents grandparents siblings`)
	// anybody are the words that fit everybody.
	anybody = setOf(`people person persons human humans adult adults`)
	// things are what photos without people are most often of.
	things = []string{"dog", "animal", "car", "food", "toy"}
	// others are who else a photo may show, for words about some people only.
	others = map[string][]string{
		"man": {"woman", "girl"}, "woman": {"man", "boy"},
		"boy": {"man", "woman", "girl"}, "girl": {"man", "boy", "woman"},
		"child": {"man", "woman"},
	}
	// alike says which of those a word is judged as.
	alike = map[string]string{
		"man": "man", "men": "man", "guy": "man", "guys": "man", "gentleman": "man",
		"woman": "woman", "women": "woman", "lady": "woman", "ladies": "woman",
		"boy": "boy", "boys": "boy", "girl": "girl", "girls": "girl",
		"child": "child", "children": "child", "kid": "child", "kids": "child",
		"baby": "child", "babies": "child", "toddler": "child", "toddlers": "child",
	}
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

// Common is what the words mean that every search is held against.
type Common struct {
	// Plain is what words mean that describe nothing.
	Plain picturenet.Meaning
	words map[string]picturenet.Meaning
}

// commonWords are the words LikeWords looks up in Common.
func commonWords() []string { return append([]string{"man", "woman", "boy", "girl"}, things...) }

// Wanted says which photos to show.
type Wanted struct {
	Meaning picturenet.Meaning
	// Plain is not set when photos are compared with a photo.
	Plain picturenet.Meaning
	// Every photo that scores at least Sure is shown, and the best Few photos
	// if they score at least Near.
	Sure, Near float64
	Few        int
	// FaceHelp is added to the score of a photo that at least Faces faces were
	// found in. Without any, a photo is judged as others are: people who turn
	// away have no face to find.
	FaceHelp float64
	Faces    int
	// Things are what a photo should be less like than what is wanted, and
	// Others are the other people it should clearly be less like.
	Things, Others []picturenet.Meaning
}

// LikeWords is for photos that show what text says. Known reports whether the
// net knows its words.
func LikeWords(text string, known bool, words picturenet.Meaning, common Common) Wanted {
	usual := usualSlope*picturenet.Likeness(words, common.Plain) + usualStart
	w := Wanted{Meaning: words, Plain: common.Plain, Few: few, Near: usual + knownNear}
	telling := tellingWords(text)
	about := func(sets ...map[string]bool) (n int) {
		for _, word := range telling {
			for _, set := range sets {
				if set[word] {
					n++
				}
			}
		}
		return n
	}
	if !known || len(telling) == 0 {
		w.Sure, w.Near = max(strangeSure, usual+strangeBeyond), usual+strangeNear
		return w
	}
	switch about(people, several) {
	case 0:
		if w.Sure = knownSure; about(broad) == len(telling) {
			w.Sure = broadSure
		}
		return w
	case len(telling):
		w.Sure, w.FaceHelp = personSure, personFace
		if about(anybody) == len(telling) {
			w.Sure = peopleSure
		}
		w.Things, w.Others = common.all(things), common.all(othersThan(telling))
	default:
		w.Sure, w.FaceHelp = knownSure, phraseFace
	}
	if w.Faces = 1; about(several) > 0 {
		w.Faces = 2
	}
	return w
}

// tellingWords are the words of a search that say what is in a photo.
func tellingWords(text string) []string {
	var telling []string
	for _, word := range plainWord.FindAllString(strings.ToLower(text), -1) {
		if !joining[word] && !vague[word] {
			telling = append(telling, word)
		}
	}
	return telling
}

// othersThan are who else could be in a photo of these people, if the words
// are all for the same ones.
func othersThan(telling []string) []string {
	who := alike[telling[0]]
	for _, word := range telling {
		if alike[word] != who {
			return nil
		}
	}
	return others[who]
}

func (c Common) all(words []string) []picturenet.Meaning {
	meanings := make([]picturenet.Meaning, len(words))
	for i, word := range words {
		meanings[i] = c.words[word]
	}
	return meanings
}

// LikePhoto is for photos similar to one.
func LikePhoto(photo picturenet.Meaning) Wanted {
	return Wanted{Meaning: photo, Sure: fitsPhoto, Near: fitsPhoto}
}

// Score is how well a photo fits that this many faces were found in. Only
// scores for the same Wanted compare.
func (w Wanted) Score(photo picturenet.Meaning, faces int) float64 {
	like := picturenet.Likeness(w.Meaning, photo)
	score := like
	if w.Plain != nil {
		score -= picturenet.Likeness(w.Plain, photo) - plainUsual
	}
	if w.FaceHelp > 0 && faces >= w.Faces {
		score += w.FaceHelp
	}
	if score < min(w.Sure, w.Near) {
		return score // it is not shown, and what follows only takes away
	}
	return score - short(like, w.Things, photo) - short(like-otherPerson, w.Others, photo)
}

// short is how much less than the likest of these a photo is like what is
// wanted.
func short(like float64, these []picturenet.Meaning, photo picturenet.Meaning) (most float64) {
	for _, this := range these {
		most = max(most, picturenet.Likeness(this, photo)-like)
	}
	return most
}

// Fits reports whether a photo with this score is shown however many others
// are.
func (w Wanted) Fits(score float64) bool { return score >= w.Sure }

// Close reports whether a photo with this score is shown if it is among the
// best few.
func (w Wanted) Close(score float64) bool { return w.Few > 0 && score >= w.Near }
