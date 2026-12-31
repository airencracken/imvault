// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"imvault/internal/models"
	"imvault/internal/picturenet"
	"imvault/internal/pictures"
)

// toward is a meaning that points mostly one way.
func toward(axis int, lean int8) picturenet.Meaning {
	m := make(picturenet.Meaning, picturenet.Size)
	m[axis], m[axis+1] = 100, lean
	return m
}

func see(t *testing.T, s *Store, ctx context.Context, content string, sight pictures.Sight) {
	t.Helper()
	if err := s.SavePhotoSight(ctx, PreviewToMeasure{content, "preview-" + content}, sight); err != nil {
		t.Fatal(err)
	}
}

func sightRows(t *testing.T, s *Store, ctx context.Context) (sights, faces int) {
	t.Helper()
	if err := s.db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM photo_sights),(SELECT count(*) FROM photo_faces)").Scan(&sights, &faces); err != nil {
		t.Fatal(err)
	}
	return sights, faces
}

func waitingFor(t *testing.T, s *Store, ctx context.Context) string {
	t.Helper()
	list, err := s.PhotosToLookAt(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range list {
		out = append(out, p.SHA256)
	}
	return strings.Join(out, " ")
}

var aFace = []picturenet.Face{{X: .1, Y: .1, Width: .2, Height: .3, Sure: .9}, {X: .5, Y: .1, Width: .2, Height: .3, Sure: .8}}

func TestPhotosWaitToBeLookedAtLatestFirst(t *testing.T) {
	s, ctx := newTestStore(t)
	owner := mustUser(t, s, ctx, "olive").ID
	for i, id := range []string{"a", "b", "c", "d"} {
		addPhoto(t, s, ctx, owner, testPhoto{id: id, content: "c" + id, size: 1, at: time.Duration(i)})
	}
	if err := s.EnsureBlob(ctx, "clip", 1, "o", "t", "", ""); err != nil { // a clip has no preview
		t.Fatal(err)
	}
	if err := s.TrashFile(ctx, "d", owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := waitingFor(t, s, ctx); got != "cc cb ca" {
		t.Fatal("waiting", got)
	}
	see(t, s, ctx, "cb", pictures.Sight{Meaning: toward(0, 0), Faces: aFace})
	see(t, s, ctx, "ca", pictures.Sight{}) // could not be read, and is not tried again
	if got := waitingFor(t, s, ctx); got != "cc" {
		t.Fatal("then waiting", got)
	}
	if seen, waiting, err := s.PhotoSearchProgress(ctx); err != nil || seen != 2 || waiting != 1 {
		t.Fatal("progress", seen, waiting, err)
	}
	if _, err := s.PhotoMeaning(ctx, "ca"); !errors.Is(err, ErrNotFound) {
		t.Fatal("an unreadable photo means", err)
	}

	// A preview made again, or a newer way of looking, starts a photo over.
	if _, err := s.db.ExecContext(ctx, "UPDATE blobs SET preview_key='again' WHERE sha256='cb'; UPDATE photo_sights SET version=version+1 WHERE sha256='ca'"); err != nil {
		t.Fatal(err)
	}
	if got := waitingFor(t, s, ctx); got != "cc cb ca" {
		t.Fatal("after changes", got)
	}
	// A late result for the old preview changes nothing.
	see(t, s, ctx, "cb", pictures.Sight{Meaning: toward(9, 0)})
	if m, err := s.PhotoMeaning(ctx, "cb"); err != nil || m[0] != 100 {
		t.Fatal("a late result was kept", err)
	}
	if _, faces := sightRows(t, s, ctx); faces != 2 {
		t.Fatal("a late result changed the faces", faces)
	}
	// Looking again replaces the faces too.
	if err := s.SavePhotoSight(ctx, PreviewToMeasure{"cb", "again"}, pictures.Sight{Meaning: toward(9, 0), Faces: aFace[:1]}); err != nil {
		t.Fatal(err)
	}
	if _, faces := sightRows(t, s, ctx); faces != 1 {
		t.Fatal("faces left over", faces)
	}
	for _, unseen := range []struct {
		q    FileQuery
		want bool
	}{{FileQuery{OwnerID: &owner}, true}, {FileQuery{OwnerID: &owner, Search: "b.jpg"}, false}} {
		if got, err := s.PhotosUnseen(ctx, unseen.q); err != nil || got != unseen.want {
			t.Error("unseen", unseen.q.Search, got, err)
		}
	}
}

// A sight is kept whole or not at all.
func TestASightIsSavedWhole(t *testing.T) {
	s, ctx := newTestStore(t)
	addPhoto(t, s, ctx, mustUser(t, s, ctx, "olive").ID, testPhoto{id: "a", content: "ca", size: 1})
	bad := pictures.Sight{Meaning: toward(0, 0), Faces: []picturenet.Face{aFace[0], {X: 2, Width: 1, Height: 1}}}
	if err := s.SavePhotoSight(ctx, PreviewToMeasure{"ca", "preview-ca"}, bad); err == nil {
		t.Fatal("a face outside the photo was kept")
	}
	if sights, faces := sightRows(t, s, ctx); sights != 0 || faces != 0 || waitingFor(t, s, ctx) != "ca" {
		t.Fatal("half of it stayed", sights, faces)
	}
	if err := s.SavePhotoSight(ctx, PreviewToMeasure{"ca", "preview-ca"}, pictures.Sight{Meaning: toward(0, 0)[:9]}); err == nil {
		t.Fatal("a short meaning was kept")
	}
}

func TestTheSwitchDeletesWhatWasLearnedAndStopsTheWork(t *testing.T) {
	s, ctx := newTestStore(t)
	owner := mustUser(t, s, ctx, "olive").ID
	addPhoto(t, s, ctx, owner, testPhoto{id: "a", content: "ca", size: 1})
	addPhoto(t, s, ctx, owner, testPhoto{id: "b", content: "cb", size: 1})
	see(t, s, ctx, "ca", pictures.Sight{Meaning: toward(0, 0), Faces: aFace})
	enabled := func() bool {
		t.Helper()
		on, err := s.PhotoSearchEnabled(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return on
	}
	if !enabled() {
		t.Fatal("it should start on")
	}

	// If the deletion fails, the switch stays on.
	if _, err := s.db.ExecContext(ctx, "CREATE TRIGGER stuck BEFORE DELETE ON photo_sights BEGIN SELECT RAISE(ABORT, 'stuck'); END"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPhotoSearch(ctx, false); err == nil || !enabled() {
		t.Fatal("switched off with everything still stored", err)
	}
	if _, err := s.db.ExecContext(ctx, "DROP TRIGGER stuck"); err != nil {
		t.Fatal(err)
	}

	if err := s.SetPhotoSearch(ctx, false); err != nil {
		t.Fatal(err)
	}
	see(t, s, ctx, "cb", pictures.Sight{Meaning: toward(0, 0), Faces: aFace}) // was under way
	if sights, faces := sightRows(t, s, ctx); enabled() || sights != 0 || faces != 0 || waitingFor(t, s, ctx) != "" {
		t.Fatal("off, but", sights, faces, waitingFor(t, s, ctx))
	}
	if _, err := s.ClearSettings(ctx); err != nil || enabled() {
		t.Fatal("clearing the settings turned it back on", err)
	}
	if err := s.SetPhotoSearch(ctx, true); err != nil || !enabled() || waitingFor(t, s, ctx) != "cb ca" {
		t.Fatal("on again", err, waitingFor(t, s, ctx))
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE settings SET value='perhaps' WHERE key=?", models.SettingPhotoSearch); err != nil {
		t.Fatal(err)
	}
	if enabled() || waitingFor(t, s, ctx) != "" {
		t.Fatal("a value nobody wrote should count as off")
	}
}

func TestDeletingAPhotoDeletesWhatWasLearned(t *testing.T) {
	s, ctx := newTestStore(t)
	olive, ash := mustUser(t, s, ctx, "olive").ID, mustUser(t, s, ctx, "ash").ID
	addPhoto(t, s, ctx, olive, testPhoto{id: "a", content: "same", size: 1})
	addPhoto(t, s, ctx, ash, testPhoto{id: "b", content: "same", size: 1})
	see(t, s, ctx, "same", pictures.Sight{Meaning: toward(0, 0), Faces: aFace})
	remove := func(id string) (sights, faces int) {
		t.Helper()
		if err := s.DeleteFile(ctx, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DeleteBlobIfUnreferenced(ctx, "same"); err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		return sightRows(t, s, ctx)
	}
	if sights, faces := remove("a"); sights != 1 || faces != 2 {
		t.Fatal("another member still has the photo, but", sights, faces)
	}
	if sights, faces := remove("b"); sights != 0 || faces != 0 {
		t.Fatal("left behind", sights, faces)
	}
	see(t, s, ctx, "same", pictures.Sight{Meaning: toward(0, 0), Faces: aFace}) // was under way
	if sights, faces := sightRows(t, s, ctx); sights != 0 || faces != 0 {
		t.Fatal("a late result came back", sights, faces)
	}
}

// What others keep to themselves changes nothing about a member's search, not
// even how many photos are shown: the best few are chosen among theirs alone.
func TestHiddenPhotosDoNotChangeASearch(t *testing.T) {
	s, ctx := newTestStore(t)
	olive, ash := mustUser(t, s, ctx, "olive").ID, mustUser(t, s, ctx, "ash").ID
	add := func(owner int64, id string, lean int8) {
		addPhoto(t, s, ctx, owner, testPhoto{id: id, content: id, size: 1})
		see(t, s, ctx, id, pictures.Sight{Meaning: toward(0, lean)})
	}
	for i := range 6 {
		add(olive, fmt.Sprintf("olive%d", i), int8(60+5*i))
	}
	want := pictures.Wanted{Meaning: toward(0, 0), Sure: 0.99, Near: 0.5, Few: 3}
	search := func() Found {
		t.Helper()
		got, err := s.PhotosLike(ctx, FileQuery{VisibleTo: &olive}, want, 100)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	alone := search()
	if !slices.Equal(alone.Contents, []string{"olive0", "olive1", "olive2"}) || alone.Fitting != 0 {
		t.Fatal(alone)
	}
	for i := range 30 { // each a better match than any of olive's
		add(ash, fmt.Sprintf("ash%02d", i), int8(i))
	}
	if got := search(); !slices.Equal(got.Contents, alone.Contents) || got.Fitting != 0 {
		t.Fatalf("photos olive cannot see turned %v into %v", alone, got)
	}
	if err := s.SetFileVisibility(ctx, "ash00", models.VisibilityMembers); err != nil {
		t.Fatal(err)
	}
	if got := search(); !slices.Equal(got.Contents, []string{"ash00", "olive0", "olive1"}) || got.Fitting != 1 {
		t.Fatal("a photo shared since:", got)
	}
}

// A stored meaning without a direction is like nothing. Allowing for the plain
// words must not turn that into a middling match.
func TestAnEmptyMeaningIsNeverFound(t *testing.T) {
	s, ctx := newTestStore(t)
	olive := mustUser(t, s, ctx, "olive").ID
	addPhoto(t, s, ctx, olive, testPhoto{id: "a", content: "a", size: 1})
	see(t, s, ctx, "a", pictures.Sight{Meaning: toward(0, 0)})
	if _, err := s.db.ExecContext(ctx, "UPDATE photo_sights SET meaning=zeroblob(512)"); err != nil {
		t.Fatal(err)
	}
	got, err := s.PhotosLike(ctx, FileQuery{OwnerID: &olive}, pictures.LikeWords("dog", true, toward(0, 0), pictures.Common{Plain: toward(5, 0)}), 10)
	if err != nil || len(got.Contents) != 0 {
		t.Fatal(got, err)
	}
}

// PhotosLike and the lists made from it agree with a plain reading of the
// rules, whatever the mix of owners, levels, trash, expiry and copies.
func TestSearchInPhotosKeepsToWhatAMemberMaySee(t *testing.T) {
	s, ctx := newTestStore(t)
	rng := rand.New(rand.NewPCG(7, 7))
	members := []int64{mustUser(t, s, ctx, "olive").ID, mustUser(t, s, ctx, "ash").ID, mustUser(t, s, ctx, "elm").ID}
	levels := []models.Visibility{models.VisibilityPrivate, models.VisibilityMembers, models.VisibilityPublic}
	type kept struct {
		id, content string
		owner       int64
		level       models.Visibility
		gone        bool
		faces       bool
		like        float64
		at          int
	}
	want := toward(0, 0)
	meanings, faces, found := map[string]picturenet.Meaning{}, map[string]bool{}, map[string]int{}
	for i := range 40 {
		content := fmt.Sprintf("c%02d", i)
		addPhoto(t, s, ctx, members[0], testPhoto{id: "seed" + content, content: content, size: 1})
		sight := pictures.Sight{Meaning: toward(0, int8(rng.IntN(120)))}
		if rng.IntN(2) == 0 {
			sight.Faces, faces[content] = aFace[:1+rng.IntN(2)], true
			found[content] = len(sight.Faces)
		}
		see(t, s, ctx, content, sight)
		meanings[content] = sight.Meaning
		if err := s.DeleteFile(ctx, "seed"+content); err != nil {
			t.Fatal(err)
		}
	}
	var files []kept
	for i := range 300 {
		f := kept{id: fmt.Sprintf("f%03d", i), content: fmt.Sprintf("c%02d", rng.IntN(40)), owner: members[rng.IntN(3)], level: levels[rng.IntN(3)], at: i}
		f.faces = faces[f.content]
		file := &models.File{ID: f.id, UserID: &f.owner, OriginalName: f.id, Ext: "jpg", Mime: "image/jpeg", Kind: models.KindImage, Size: 1, SHA256: f.content,
			Visibility: f.level, CreatedAt: time.Unix(1_700_000_000+int64(i), 0)}
		if rng.IntN(6) == 0 {
			past := time.Now().Add(-time.Hour)
			file.ExpiresAt, f.gone = &past, true
		}
		if err := s.CreateFile(ctx, file); err != nil {
			t.Fatal(err)
		}
		if !f.gone && rng.IntN(6) == 0 {
			if err := s.TrashFile(ctx, f.id, f.owner, time.Now()); err != nil {
				t.Fatal(err)
			}
			f.gone = true
		}
		files = append(files, f)
	}
	for round := range 120 {
		viewer := members[rng.IntN(3)]
		floor, onlyFaces := 0.6+0.4*rng.Float64(), rng.IntN(2) == 0
		wanted := pictures.Wanted{Meaning: want, Sure: floor, Near: floor - 0.3*rng.Float64(), Few: rng.IntN(8)}
		if rng.IntN(2) == 0 {
			wanted.FaceHelp, wanted.Faces = 0.2*rng.Float64(), 1+rng.IntN(2)
		}
		if round%5 == 0 { // nothing fits, and everything comes close
			wanted.Sure, wanted.Near, wanted.Few = 3, -3, 1+rng.IntN(5)
		}
		if rng.IntN(2) == 0 {
			wanted.Plain = toward(1, 0)
		}
		q, sees := FileQuery{OwnerID: &viewer, WithFaces: onlyFaces, Limit: 500}, func(f kept) bool { return f.owner == viewer }
		if round%2 == 0 {
			q.OwnerID, q.VisibleTo, q.OtherThan = nil, &viewer, "c07"
			sees = func(f kept) bool {
				return f.content != "c07" && (f.owner == viewer || f.level != models.VisibilityPrivate)
			}
		}
		most := 1 + rng.IntN(50)
		var match []kept
		for _, f := range files {
			f.like = picturenet.Likeness(want, meanings[f.content])
			if wanted.Plain != nil {
				f.like -= picturenet.Likeness(wanted.Plain, meanings[f.content]) - 0.342
			}
			if wanted.FaceHelp > 0 && found[f.content] >= wanted.Faces {
				f.like += wanted.FaceHelp // in the order too
			}
			if !f.gone && sees(f) && (f.faces || !onlyFaces) {
				match = append(match, f)
			}
		}
		slices.SortFunc(match, func(a, b kept) int {
			return cmp.Or(cmp.Compare(b.like, a.like), cmp.Compare(a.content, b.content), cmp.Compare(b.at, a.at))
		})
		var contents, ids []string
		fitting, place := 0, map[string]int{} // among all the content, shown or not
		for _, f := range match {
			if _, met := place[f.content]; !met {
				place[f.content] = len(place)
				fits := f.like >= wanted.Sure
				if len(contents) < most && (fits || place[f.content] < wanted.Few && f.like >= wanted.Near) {
					contents = append(contents, f.content)
					if fits {
						fitting++
					}
				}
			}
			if slices.Contains(contents, f.content) {
				ids = append(ids, f.id)
			}
		}
		got, err := s.PhotosLike(ctx, q, wanted, most)
		if err != nil || !slices.Equal(got.Contents, contents) || got.Fitting != fitting {
			t.Fatalf("round %d: found %v, not %v with %d fitting (%v)", round, got, contents, fitting, err)
		}
		q.Looks = got.Contents
		listed, err := s.ListFiles(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var listedIDs []string
		for _, f := range listed {
			listedIDs = append(listedIDs, f.ID)
		}
		if total, err := s.CountFiles(ctx, q); err != nil || total != len(ids) || !slices.Equal(listedIDs, ids) {
			t.Fatalf("round %d: listed %v of %d, not %v (%v)", round, listedIDs, total, ids, err)
		}
	}
	// Content chosen elsewhere still shows only what the viewer may see.
	all := make([]string, 0, 40)
	for content := range meanings {
		all = append(all, content)
	}
	listed, err := s.ListFiles(ctx, FileQuery{VisibleTo: &members[1], Looks: all, Limit: 500})
	if err != nil || len(listed) == 0 {
		t.Fatal(len(listed), err)
	}
	for _, f := range listed {
		if !f.OwnedBy(members[1]) && f.Visibility.IsPrivate() {
			t.Error("shows a private photo of somebody else", f.ID)
		}
	}
	if none, err := s.ListFiles(ctx, FileQuery{VisibleTo: &members[1], Looks: []string{}}); err != nil || len(none) != 0 {
		t.Error("finding nothing lists", len(none), err)
	}
}
