// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/quick"
	"time"

	"imvault/internal/models"
	"imvault/internal/photolook"
)

// aLook is a look of its own; near turns it into a copy's.
func aLook(seed uint64) photolook.Look {
	rng := rand.New(rand.NewPCG(seed, 3))
	grid := make([]byte, photolook.GridSize)
	for i := range grid {
		grid[i] = uint8(rng.IntN(256))
	}
	return photolook.Look{Comparable: true, Hash: rng.Uint64(), Grid: grid, Judged: true, Sharp: 0.7}
}

func near(look photolook.Look, sharp float64) photolook.Look {
	look.Hash ^= 3
	look.Sharp = sharp
	return look
}

type testPhoto struct {
	id, content   string
	width, height int
	size          int64
	look          *photolook.Look
	at            time.Duration
	kind          models.Kind
}

func addPhoto(t *testing.T, s *Store, ctx context.Context, owner int64, p testPhoto) {
	t.Helper()
	preview := "preview-" + p.content
	if err := s.EnsureBlob(ctx, p.content, p.size, "o-"+p.content, "t-"+p.content, preview, ""); err != nil {
		t.Fatal(err)
	}
	if p.kind == "" {
		p.kind = models.KindImage
	}
	if err := s.CreateFile(ctx, &models.File{ID: p.id, UserID: &owner, OriginalName: p.id + ".jpg", Ext: "jpg", Mime: "image/jpeg", Kind: p.kind,
		Width: p.width, Height: p.height, Size: p.size, SHA256: p.content, Visibility: models.VisibilityPrivate, CreatedAt: time.Unix(1_700_000_000, 0).Add(p.at)}); err != nil {
		t.Fatal(err)
	}
	if p.look != nil {
		if err := s.SavePhotoLook(ctx, PreviewToMeasure{p.content, preview}, *p.look); err != nil {
			t.Fatal(err)
		}
	}
}

func setIDs(t *testing.T, s *Store, ctx context.Context, owner int64) string {
	t.Helper()
	sets, err := s.Lookalikes(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, set := range sets {
		var ids []string
		for _, photo := range set {
			ids = append(ids, photo.ID)
		}
		out = append(out, strings.Join(ids, " "))
	}
	return strings.Join(out, " | ")
}

func TestLookalikesGroupsAPhotoWithItsCopies(t *testing.T) {
	s, ctx := newTestStore(t)
	owner, other := mustUser(t, s, ctx, "olive").ID, mustUser(t, s, ctx, "ash").ID
	boat, dog, lake := aLook(1), aLook(2), aLook(3)
	boatCopy, dogCopy := near(boat, .9), near(dog, .8)
	for _, p := range []testPhoto{
		{id: "boat-small", content: "b2", width: 800, height: 600, size: 90, look: &boatCopy, at: 1},
		{id: "boat", content: "b1", width: 4000, height: 3000, size: 900, look: &boat, at: 2},
		{id: "boat-again", content: "b1", width: 4000, height: 3000, size: 900, at: 3},
		{id: "boat-tall", content: "b3", width: 600, height: 800, size: 90, look: &boatCopy, at: 3},
		{id: "dog", content: "d1", width: 4000, height: 3000, size: 900, look: &dog, at: time.Hour},
		{id: "dog-later", content: "d2", width: 4000, height: 3000, size: 905, look: &dogCopy, at: time.Hour},
		{id: "lake", content: "l1", width: 4000, height: 3000, size: 900, look: &lake},
	} {
		addPhoto(t, s, ctx, owner, p)
	}
	addPhoto(t, s, ctx, other, testPhoto{id: "their-boat", content: "b9", width: 4000, height: 3000, size: 900, look: &boatCopy})
	addPhoto(t, s, ctx, other, testPhoto{id: "their-lake", content: "l1", width: 4000, height: 3000, size: 900})
	// The same picture, uploaded first by someone else.
	addPhoto(t, s, ctx, other, testPhoto{id: "their-dog", content: "d1", width: 4000, height: 3000, size: 900, at: -time.Hour})
	if got := setIDs(t, s, ctx, owner); got != "dog-later dog | boat boat-small" {
		t.Fatalf("sets: %q", got)
	}
	if got := setIDs(t, s, ctx, other); got != "" {
		t.Fatalf("another member's sets: %q", got)
	}
	sets, err := s.Lookalikes(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	dogs, boats := sets[0], sets[1]
	if !dogs[0].Sharpest || dogs[1].Sharpest || dogs[0].Largest || dogs[0].LargestFile || dogs[1].LargestFile {
		t.Errorf("dogs: %+v %+v", dogs[0], dogs[1])
	}
	// A smaller copy always measures sharper, so nothing is said about it.
	if !boats[0].Largest || boats[1].Largest || boats[0].Sharpest || boats[1].Sharpest {
		t.Errorf("boats: %+v %+v", boats[0], boats[1])
	}

	// Trash takes a photo out, and an answer keeps two apart in any order.
	if err := s.TrashFile(ctx, "boat-small", owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := setIDs(t, s, ctx, owner); got != "dog-later dog" {
		t.Fatalf("after Trash: %q", got)
	}
	if err := s.MarkDifferent(ctx, owner, "dog-later", []string{"dog"}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDifferent(ctx, owner, "dog", []string{"dog-later"}); err != nil {
		t.Fatal("answering again", err)
	}
	if got := setIDs(t, s, ctx, owner); got != "" {
		t.Fatalf("after an answer: %q", got)
	}
	if different, fine, err := s.PhotoAnswers(ctx, owner); err != nil || !different || fine {
		t.Fatal("answers", different, fine, err)
	}
	if err := s.ForgetDifferent(ctx, other); err != nil {
		t.Fatal(err)
	}
	if got := setIDs(t, s, ctx, owner); got != "" {
		t.Fatal("another member took the answer back")
	}
	if err := s.ForgetDifferent(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if got := setIDs(t, s, ctx, owner); got != "dog-later dog" {
		t.Fatalf("after taking it back: %q", got)
	}
	// Photos already kept together in a stack are settled.
	if _, err := s.CreatePhotoStack(ctx, owner, []string{"dog", "dog-later"}, "dog"); err != nil {
		t.Fatal(err)
	}
	if got := setIDs(t, s, ctx, owner); got != "" {
		t.Fatalf("a stack was listed: %q", got)
	}
}

func TestLargestFileIsMarkedAmongEqualSizes(t *testing.T) {
	s, ctx := newTestStore(t)
	owner := mustUser(t, s, ctx, "olive").ID
	look := aLook(1)
	soft := near(look, .66)
	addPhoto(t, s, ctx, owner, testPhoto{id: "again", content: "a1", width: 4000, height: 3000, size: 100, look: &look})
	addPhoto(t, s, ctx, owner, testPhoto{id: "original", content: "a2", width: 4000, height: 3000, size: 900, look: &soft})
	sets, err := s.Lookalikes(ctx, owner)
	if err != nil || len(sets) != 1 {
		t.Fatal(sets, err)
	}
	first, second := sets[0][0], sets[0][1]
	if first.ID != "original" || !first.LargestFile || first.Largest || second.LargestFile || first.Sharpest || second.Sharpest {
		t.Fatalf("%+v %+v", first, second)
	}
}

func TestASmallerCopyDoesNotHideTheSharpest(t *testing.T) {
	s, ctx := newTestStore(t)
	owner := mustUser(t, s, ctx, "olive").ID
	sharp := aLook(1)
	soft, small := near(sharp, .3), near(sharp, .95)
	addPhoto(t, s, ctx, owner, testPhoto{id: "soft", content: "c1", width: 4000, height: 3000, size: 100, look: &soft})
	addPhoto(t, s, ctx, owner, testPhoto{id: "sharp", content: "c2", width: 4000, height: 3000, size: 900, look: &sharp})
	addPhoto(t, s, ctx, owner, testPhoto{id: "small", content: "c3", width: 800, height: 600, size: 90, look: &small})
	sets, err := s.Lookalikes(ctx, owner)
	if err != nil || len(sets) != 1 || len(sets[0]) != 3 {
		t.Fatal(sets, err)
	}
	for _, photo := range sets[0] {
		if photo.Sharpest != (photo.ID == "sharp") {
			t.Errorf("%s: sharpest %v", photo.ID, photo.Sharpest)
		}
	}
}

func TestManyCopiesFormSetsOfAtMostTwelve(t *testing.T) {
	s, ctx := newTestStore(t)
	owner := mustUser(t, s, ctx, "olive").ID
	look := aLook(1)
	for i := range MaxLookalikes + 3 {
		name := fmt.Sprintf("copy%02d", i)
		addPhoto(t, s, ctx, owner, testPhoto{id: name, content: name, width: 400, height: 300, size: 10, look: &look})
	}
	sets, err := s.Lookalikes(ctx, owner)
	if err != nil || len(sets) != 2 || len(sets[0])+len(sets[1]) != MaxLookalikes+3 || max(len(sets[0]), len(sets[1])) != MaxLookalikes {
		t.Fatal(len(sets), err)
	}
}

// However many copies there are, sets stay small, share nothing and leave
// nobody out who has a partner.
func TestLookalikeSetsNeverShareAPhoto(t *testing.T) {
	t.Parallel()
	check := func(seed uint64) bool {
		rng := rand.New(rand.NewPCG(seed, 9))
		var contents []string
		var hashes []uint64
		photos := map[string]*Lookalike{}
		different := map[contentPair]bool{}
		for i := range 60 {
			look := near(aLook(uint64(rng.IntN(4))), rng.Float64())
			sha := fmt.Sprintf("%03d", i)
			contents, hashes = append(contents, sha), append(hashes, look.Hash)
			if rng.IntN(10) > 0 {
				photos[sha] = &Lookalike{File: &models.File{ID: sha, SHA256: sha, Width: 1000 + rng.IntN(30), Height: 1000, Size: int64(rng.IntN(500))}, Look: look, stack: int64(rng.IntN(4))}
			}
			if i > 0 {
				different[newContentPair(sha, contents[rng.IntN(i)])] = true
			}
		}
		seen := map[string]bool{}
		for _, set := range lookalikeSets(contents, photolook.Nearby(hashes), photos, different) {
			if len(set) < 2 || len(set) > MaxLookalikes {
				return false
			}
			for i, a := range set {
				if seen[a.ID] {
					return false
				}
				seen[a.ID] = true
				for _, b := range set[:i] {
					if different[newContentPair(a.SHA256, b.SHA256)] || a.stack != 0 && a.stack == b.stack || !photolook.Near(a.Look.Hash, b.Look.Hash) {
						return false
					}
				}
			}
		}
		return len(seen) > 0
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 100}); err != nil {
		t.Fatal(err)
	}
}

func TestBlurryListsOnlyTheMembersUnansweredPhotos(t *testing.T) {
	s, ctx := newTestStore(t)
	owner, other := mustUser(t, s, ctx, "olive").ID, mustUser(t, s, ctx, "ash").ID
	soft, edge, unjudged := aLook(1), aLook(2), aLook(3)
	soft.Sharp, edge.Sharp, unjudged.Sharp, unjudged.Judged = .2, photolook.BlurryBelow, .1, false
	addPhoto(t, s, ctx, owner, testPhoto{id: "soft", content: "s1", look: &soft, at: 1})
	addPhoto(t, s, ctx, owner, testPhoto{id: "soft-too", content: "s2", look: &soft, at: time.Hour})
	addPhoto(t, s, ctx, owner, testPhoto{id: "edge", content: "e1", look: &edge})
	addPhoto(t, s, ctx, owner, testPhoto{id: "unjudged", content: "u1", look: &unjudged})
	addPhoto(t, s, ctx, other, testPhoto{id: "theirs", content: "s1"})
	list := func(member int64) string {
		t.Helper()
		files, err := s.Blurry(ctx, member, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, f := range files {
			ids = append(ids, f.ID)
		}
		if n, err := s.CountBlurry(ctx, member); err != nil || n != len(ids) {
			t.Fatalf("count %d for %v: %v", n, ids, err)
		}
		return strings.Join(ids, " ")
	}
	if got := list(owner); got != "soft-too soft" {
		t.Fatalf("blurry: %q", got)
	}
	if err := s.MarkFine(ctx, owner, "soft"); err != nil {
		t.Fatal(err)
	}
	if got := list(owner) + "/" + list(other); got != "soft-too/theirs" {
		t.Fatalf("after an answer: %q", got)
	}
	if err := s.TrashFile(ctx, "soft-too", owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := list(owner); got != "" {
		t.Fatalf("Trash is listed: %q", got)
	}
	if err := s.ForgetFine(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if got := list(owner); got != "soft" {
		t.Fatalf("after taking it back: %q", got)
	}
}

func TestAnswersNeedOwnPhotosAndAreAllOrNothing(t *testing.T) {
	s, ctx := newTestStore(t)
	owner, other := mustUser(t, s, ctx, "olive").ID, mustUser(t, s, ctx, "ash").ID
	for _, p := range []testPhoto{{id: "one", content: "c1"}, {id: "two", content: "c2"}, {id: "twin", content: "c1"}, {id: "gone", content: "c3"}, {id: "clip", content: "c5", kind: models.KindVideo}} {
		addPhoto(t, s, ctx, owner, p)
	}
	addPhoto(t, s, ctx, other, testPhoto{id: "theirs", content: "c4"})
	if err := s.TrashFile(ctx, "gone", owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	many := slices.Repeat([]string{"two"}, MaxLookalikes)
	for name, tc := range map[string]struct {
		id     string
		others []string
		want   error
	}{
		"no others":         {"one", nil, ErrConflict},
		"too many":          {"one", many, ErrConflict},
		"its own twin":      {"one", []string{"two", "twin"}, ErrConflict},
		"someone else's":    {"one", []string{"two", "theirs"}, ErrNotFound},
		"about another's":   {"theirs", []string{"one"}, ErrNotFound},
		"in Trash":          {"one", []string{"two", "gone"}, ErrNotFound},
		"a clip":            {"one", []string{"two", "clip"}, ErrNotFound},
		"unknown":           {"one", []string{"two", "' OR 1=1 --"}, ErrNotFound},
		"nothing at all":    {"", []string{""}, ErrNotFound},
		"unknown to itself": {"nope", []string{"one"}, ErrNotFound},
	} {
		if err := s.MarkDifferent(ctx, owner, tc.id, tc.others); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	for _, id := range []string{"", "theirs", "gone", "clip", "nope"} {
		if err := s.MarkFine(ctx, owner, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("fine %q: %v", id, err)
		}
	}
	if different, fine, err := s.PhotoAnswers(ctx, owner); err != nil || different || fine {
		t.Fatal("a refused answer was kept", different, fine, err)
	}
}

func TestPreviewsWaitUntilMeasuredAndAgainWhenRemade(t *testing.T) {
	s, ctx := newTestStore(t)
	owner := mustUser(t, s, ctx, "olive").ID
	addPhoto(t, s, ctx, owner, testPhoto{id: "a", content: "a1"})
	addPhoto(t, s, ctx, owner, testPhoto{id: "b", content: "b1"})
	if err := s.EnsureBlob(ctx, "unused", 1, "o", "t", "p", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureBlob(ctx, "clip", 1, "o", "t", "", ""); err != nil {
		t.Fatal(err)
	}
	mustContent := func(after string, limit int, want ...string) {
		t.Helper()
		list, err := s.PreviewsToMeasure(ctx, after, limit)
		var got []string
		for _, p := range list {
			got = append(got, p.SHA256)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("after %q: %v, want %v (%v)", after, got, want, err)
		}
	}
	waiting := func(want bool) {
		t.Helper()
		if got, err := s.PhotosUnmeasured(ctx, owner); err != nil || got != want {
			t.Fatal("waiting", got, err)
		}
	}
	mustContent("", 10, "a1", "b1")
	if err := s.SavePhotoLook(ctx, PreviewToMeasure{"b1", "an old preview"}, aLook(1)); err != nil {
		t.Fatal(err)
	}
	mustContent("a1", 10, "b1")
	mustContent("", 1, "a1")
	waiting(true)
	// Even a picture that could not be measured is done with.
	for _, p := range []PreviewToMeasure{{"a1", "preview-a1"}, {"b1", "preview-b1"}, {"nope", "x"}} {
		if err := s.SavePhotoLook(ctx, p, photolook.Look{}); err != nil {
			t.Fatal(err)
		}
	}
	mustContent("", 10)
	waiting(false)
	if err := s.SetBlobRenditions(ctx, "a1", Renditions{Thumb: "t2", Preview: "p2"}); err != nil {
		t.Fatal(err)
	}
	mustContent("", 10, "a1")
	if _, err := s.db.ExecContext(ctx, "UPDATE photo_looks SET version=version+1 WHERE sha256='b1'"); err != nil {
		t.Fatal(err)
	}
	mustContent("", 10, "a1", "b1")
	waiting(true)
}
