// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"imvault/internal/models"
	"imvault/internal/picturenet"
	"imvault/internal/pictures"
	"imvault/internal/store"
)

// PictureReader looks at photos and reads searches. pictures.Reader is the
// real one.
type PictureReader interface {
	Look(ctx context.Context, preview []byte) (pictures.Sight, error)
	Words(text string) (pictures.Wanted, error)
}

const (
	// photosFound bounds how many photos a search by contents shows. Later
	// ones are poor guesses.
	photosFound = 480
	// photosHinted is how many show above the matches by name: one row, or
	// two on a phone.
	photosHinted = 6
	similarShown = 48

	lookBatch = 20
	// lookLimit bounds the time for one photo.
	lookLimit = 2 * time.Minute
)

// photoSearch reports whether photos are looked at here. A setting that cannot
// be read counts as off.
func (s *Server) photoSearch(ctx context.Context) bool {
	if s.Pictures == nil {
		return false
	}
	on, err := s.store.PhotoSearchEnabled(ctx)
	if err != nil {
		s.log.Error("photo search", "error", err)
		return false
	}
	return on
}

// photoFilters are a photo list's filters by what photos show.
type photoFilters struct {
	On    bool // photos are looked at here
	Shows bool // the list is what was found in photos, not by name
	Faces bool // only photos a face was found in
	// Named and Total count the matches by name, and all in the list.
	Named, Total int
	// Hint is the start of what was found in photos, out of Hinted, for above
	// the matches by name.
	Hint   []*models.File
	Hinted int
	// Unsure says that no photo found fits the words well.
	Unsure bool
	// HasFaces says that the face filter would leave something.
	HasFaces bool
	// Waiting says that some photos in the list were not looked at yet.
	Waiting bool
}

// photoFilterFields are the form fields that carry the filters.
var photoFilterFields = []string{"in", "faces"}

// set adds the filters to the address of a list.
func (p photoFilters) set(query url.Values) {
	if p.Shows {
		query.Set("in", "photo")
	}
	if p.Faces {
		query.Set("faces", "1")
	}
}

// photoFilters reads the filters and reports whether the address asks for what
// photos show. When photo search is off they mean nothing, so an old address
// still shows the list.
func (s *Server) photoFilters(ctx context.Context, query url.Values, p *photoFilters) (asked bool) {
	if !s.photoSearch(ctx) {
		return false
	}
	p.On, p.Faces = true, query.Get("faces") == "1"
	return query.Get("in") == "photo" && strings.TrimSpace(query.Get("q")) != ""
}

// applyPhotoFilters narrows filter as the address of a photo in a list says.
func (s *Server) applyPhotoFilters(ctx context.Context, query url.Values, filter *store.FileQuery) (p photoFilters, err error) {
	p.Shows = s.photoFilters(ctx, query, &p)
	filter.WithFaces = p.Faces
	if p.Shows {
		err = s.searchPhotos(ctx, &p, filter)
	}
	return p, err
}

// searchPhotos turns a search by name into one by what photos show.
func (s *Server) searchPhotos(ctx context.Context, p *photoFilters, filter *store.FileQuery) error {
	text := filter.Search
	filter.Search = ""
	want, err := s.Pictures.Words(text)
	if errors.Is(err, picturenet.ErrNoResult) {
		filter.Looks = []string{}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the search: %w", err)
	}
	found, err := s.store.PhotosLike(ctx, *filter, want, photosFound)
	filter.Looks = found.Contents
	p.Unsure = len(found.Contents) > 0 && found.Fitting == 0
	return err
}

// hintPhotos adds the best of what was found in photos. The list works without
// it, so a failure is only logged.
func (s *Server) hintPhotos(ctx context.Context, p *photoFilters, found store.FileQuery) {
	var err error
	if p.Hinted, err = s.store.CountFiles(ctx, found); err == nil {
		found.Limit, found.SortTaken = photosHinted, false
		p.Hint, err = s.store.ListFiles(ctx, found)
	}
	if err != nil {
		s.log.Error("search in photos", "error", err)
	}
}

// describePhotos finds out whether the face filter helps in a list, and
// whether what is missing from it may still turn up.
func (s *Server) describePhotos(ctx context.Context, p *photoFilters, filter store.FileQuery, searched bool) {
	if !p.On {
		return
	}
	var err error
	if !p.Faces {
		filter.WithFaces = true
		if p.HasFaces, err = s.store.AnyFile(ctx, filter); err != nil {
			s.log.Error("photos with faces", "error", err)
		}
	}
	if p.Shows || p.Faces || searched && p.Total == 0 {
		if p.Waiting, err = s.store.PhotosUnseen(ctx, store.FileQuery{OwnerID: filter.OwnerID, VisibleTo: filter.VisibleTo}); err != nil {
			s.log.Error("photos not looked at", "error", err)
		}
	}
}

// similarView is the photos like one photo.
type similarView struct {
	base
	File    *models.File
	Grid    fileCardsView
	Seen    bool // the photo was looked at
	Waiting bool // some photos were not
}

// handleSimilar shows a member the photos most like one they can see, among
// all they can see.
func (s *Server) handleSimilar(w http.ResponseWriter, r *http.Request) {
	if !s.photoSearch(r.Context()) {
		s.notFound(w, r, "Page not found.")
		return
	}
	file, ok := s.lookupVisibleFile(w, r)
	if !ok {
		return
	}
	noStore(w)
	ctx, user := r.Context(), currentUser(r.Context())
	view := similarView{base: s.base(r, "More like this"), File: file}
	files, err := s.similarPhotos(ctx, user, file)
	view.Seen = err == nil
	if err == nil || errors.Is(err, store.ErrNotFound) {
		view.Waiting, err = s.store.PhotosUnseen(ctx, store.FileQuery{VisibleTo: &user.ID})
	}
	if err != nil {
		s.log.Error("similar photos", "id", file.ID, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Similar photos couldn't be loaded. Please try again.")
		return
	}
	view.Grid = s.feedGrid(r, files, "No photo you can see is much like this one.")
	view.Grid.ReadingList = r.URL.Path
	s.renderPage(w, r, http.StatusOK, "similar", view)
}

// similarPhotos returns store.ErrNotFound for a photo that was not looked at.
func (s *Server) similarPhotos(ctx context.Context, user *models.User, file *models.File) ([]*models.File, error) {
	want, err := s.store.PhotoMeaning(ctx, file.SHA256)
	if err != nil {
		return nil, err
	}
	filter := store.FileQuery{VisibleTo: &user.ID, OtherThan: file.SHA256}
	found, err := s.store.PhotosLike(ctx, filter, pictures.LikePhoto(want), similarShown)
	if err != nil {
		return nil, err
	}
	filter.Looks, filter.Limit = found.Contents, similarShown
	return s.store.ListFiles(ctx, filter)
}

// offersSimilar reports whether a photo's page links to the photos like it.
func (s *Server) offersSimilar(ctx context.Context, user *models.User, file *models.File) bool {
	if user == nil || !s.photoSearch(ctx) {
		return false
	}
	_, err := s.store.PhotoMeaning(ctx, file.SHA256)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log.Warn("offer similar photos", "id", file.ID, "error", err)
	}
	return err == nil
}

// photoSearchSetting is what the settings page says about the switch.
type photoSearchSetting struct {
	Offered, On   bool
	Seen, Waiting int
}

func (s *Server) photoSearchSetting(ctx context.Context) photoSearchSetting {
	view := photoSearchSetting{Offered: s.Pictures != nil, On: s.photoSearch(ctx)}
	if view.On {
		var err error
		if view.Seen, view.Waiting, err = s.store.PhotoSearchProgress(ctx); err != nil {
			s.log.Error("admin settings: photo search", "error", err)
		}
	}
	return view
}

// handleAdminPhotoSearch turns photo search on or off for everybody.
func (s *Server) handleAdminPhotoSearch(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form could not be read.")
		return
	}
	choice := r.PostForm.Get("photo_search")
	if choice != "on" && choice != "off" {
		s.fail(w, r, http.StatusBadRequest, "Choose whether photo search is on or off.")
		return
	}
	on := choice == "on"
	if err := s.store.SetPhotoSearch(r.Context(), on); err != nil {
		s.log.Error("admin settings: photo search", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The setting couldn't be saved. Please try again.")
		return
	}
	s.log.Info("photo search switched", "actor", currentUser(r.Context()).ID, "on", on)
	message := "Photo search is off, and everything it learned from photos was deleted."
	if on {
		message = "Photo search is on. Imvault looks at the photos already here little by little."
		s.lookSoon()
	}
	s.redirectFlash(w, r, "/admin/settings", flashNotice, message)
}

// lookSoon wakes the background pass. It never waits.
func (s *Server) lookSoon() {
	select {
	case s.look <- struct{}{}:
	default: // it is about to run anyway
	}
}

// lookLoop looks at new uploads soon after they are stored, and at the rest of
// the library little by little, until ctx is canceled.
func (s *Server) lookLoop(ctx context.Context) {
	if s.Pictures == nil {
		return
	}
	interval := s.cfg.CleanupInterval
	if interval <= 0 {
		interval = 15 * time.Minute
	}
	rest := func(worked time.Duration) bool {
		// Work a quarter of the time at most, on one core.
		return sleep(ctx, max(3*worked, 20*time.Millisecond))
	}
	for {
		if n, err := s.lookAtPhotos(ctx, rest); err != nil && ctx.Err() == nil {
			s.log.Warn("look at photos: some are left for later", "error", err)
		} else if n > 0 {
			s.log.Info("looked at photos for search", "count", n)
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.look:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// lookAtPhotos looks at every waiting photo, one at a time and the latest
// first. Each result is saved at once, so a restart goes on where it stopped.
func (s *Server) lookAtPhotos(ctx context.Context, rest func(time.Duration) bool) (seen int, err error) {
	failed := map[string]bool{} // left for the next round
	inARow := 0
	for {
		batch, listErr := s.store.PhotosToLookAt(ctx, lookBatch+len(failed))
		if listErr != nil {
			return seen, listErr
		}
		batch = slices.DeleteFunc(batch, func(p store.PreviewToMeasure) bool { return failed[p.SHA256] })
		if len(batch) == 0 {
			return seen, err
		}
		for i, p := range batch {
			if i > 0 && (s.newUpload() || !s.photoSearch(ctx)) {
				break // list again
			}
			start := time.Now()
			if one := s.lookAtOne(ctx, p); one != nil {
				err, failed[p.SHA256] = one, true
				if inARow++; inARow == maxMeasureFailures {
					return seen, err
				}
			} else {
				seen++
				inARow = 0
			}
			if !rest(time.Since(start)) {
				return seen, ctx.Err()
			}
		}
	}
}

// newUpload reports whether something was stored since the photos were listed.
func (s *Server) newUpload() bool {
	select {
	case <-s.look:
		return true
	default:
		return false
	}
}

func (s *Server) lookAtOne(ctx context.Context, p store.PreviewToMeasure) error {
	raw, err := s.readPreview(ctx, p.PreviewKey)
	if err != nil {
		return err
	}
	looking, cancel := context.WithTimeout(ctx, lookLimit)
	defer cancel()
	sight, err := s.Pictures.Look(looking, raw)
	if errors.Is(err, pictures.ErrUnreadable) {
		// The empty sight says that it was tried.
		s.log.Debug("look at photo", "sha256", p.SHA256, "error", err)
		sight = pictures.Sight{}
	} else if err != nil {
		return fmt.Errorf("look at preview %s: %w", p.PreviewKey, err)
	}
	return s.store.SavePhotoSight(ctx, p, sight)
}

// readPreview loads a stored preview. It returns nothing for one too large to
// look at, now or later.
func (s *Server) readPreview(ctx context.Context, key string) ([]byte, error) {
	src, err := s.objects.Open(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("open preview %s: %w", key, err)
	}
	defer s.closeLogged(src, "preview")
	raw, err := io.ReadAll(io.LimitReader(src, maxPreviewBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read preview %s: %w", key, err)
	}
	if len(raw) > maxPreviewBytes {
		return nil, nil
	}
	return raw, nil
}
