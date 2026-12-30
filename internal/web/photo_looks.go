// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/airencracken/comfylib/navigation"
	"imvault/internal/models"
	"imvault/internal/photolook"
	"imvault/internal/store"
)

const (
	// How many of each the Duplicates page shows before linking to the rest.
	lookalikesShown = 2
	blurryShown     = 6

	lookalikesPerPage = 12

	measureBatch = 50
	// maxPreviewBytes bounds the preview read into memory to measure it.
	maxPreviewBytes = 32 << 20
	// maxMeasureFailures is how many photos in a row may fail before the rest
	// wait for the next round: the storage is probably away.
	maxMeasureFailures = 5
)

// photoLooksView is what the two lists show.
type photoLooksView struct {
	base
	Sets       [][]*store.Lookalike
	Blurry     []*models.File
	Total      int
	Waiting    bool // some photos were not looked at yet
	Answered   bool // the member answered before and can take that back
	Path       string
	Pagination paginationView
}

// Link opens a photo in a way that leads back to its place in this list.
func (v photoLooksView) Link(id string) string {
	return navigation.Link("/f/"+id, navigation.Anchor(v.Path, "file-"+id))
}

// lookalikeSetView is one set, with the page it is on.
type lookalikeSetView struct {
	View photoLooksView
	Set  []*store.Lookalike
}

func (s *Server) showLookalikes(w http.ResponseWriter, r *http.Request) {
	s.showPhotoLooks(w, r, "lookalikes", "Photos that look alike", func(ctx context.Context, owner int64, view *photoLooksView) error {
		sets, err := s.store.Lookalikes(ctx, owner)
		if err != nil {
			return err
		}
		view.Total = len(sets)
		page, pager := paginate(r, len(sets), lookalikesPerPage)
		view.Pagination = pager
		first := min((page-1)*lookalikesPerPage, len(sets))
		view.Sets = sets[first:min(first+lookalikesPerPage, len(sets))]
		view.Answered, _, err = s.store.PhotoAnswers(ctx, owner)
		return err
	})
}

func (s *Server) showBlurry(w http.ResponseWriter, r *http.Request) {
	s.showPhotoLooks(w, r, "blurry", "Blurry photos", func(ctx context.Context, owner int64, view *photoLooksView) error {
		var err error
		if view.Total, err = s.store.CountBlurry(ctx, owner); err != nil {
			return err
		}
		page, pager := pagination(r, view.Total)
		view.Pagination = pager
		if view.Blurry, err = s.store.Blurry(ctx, owner, defaultPageSize, (page-1)*defaultPageSize); err != nil {
			return err
		}
		_, view.Answered, err = s.store.PhotoAnswers(ctx, owner)
		return err
	})
}

func (s *Server) showPhotoLooks(w http.ResponseWriter, r *http.Request, page, title string, load func(context.Context, int64, *photoLooksView) error) {
	noStore(w)
	owner := currentUser(r.Context()).ID
	view := photoLooksView{base: s.base(r, title)}
	err := load(r.Context(), owner, &view)
	if err == nil {
		view.Waiting, err = s.store.PhotosUnmeasured(r.Context(), owner)
	}
	if err != nil {
		s.log.Error("list "+page+" photos", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "These photos couldn't be loaded.")
		return
	}
	view.Path = r.URL.Path
	if view.Pagination.Page > 1 {
		view.Path += fmt.Sprintf("?page=%d", view.Pagination.Page)
	}
	s.renderPage(w, r, http.StatusOK, page, view)
}

// addPhotoLooks fills in the start of both lists for the Duplicates page.
func (s *Server) addPhotoLooks(ctx context.Context, owner int64, view *duplicateReviewView) error {
	sets, err := s.store.Lookalikes(ctx, owner)
	if err != nil {
		return err
	}
	view.Lookalikes = photoLooksView{base: view.base, Total: len(sets), Sets: sets[:min(lookalikesShown, len(sets))], Path: "/duplicates"}
	view.Blurry = photoLooksView{base: view.base, Path: "/duplicates"}
	if view.Blurry.Total, err = s.store.CountBlurry(ctx, owner); err != nil {
		return err
	}
	if view.Blurry.Blurry, err = s.store.Blurry(ctx, owner, blurryShown, 0); err != nil {
		return err
	}
	view.Waiting, err = s.store.PhotosUnmeasured(ctx, owner)
	return err
}

// answerPhotoLooks handles "These are different", "This one is fine" and
// taking all such answers back.
func (s *Server) answerPhotoLooks(w http.ResponseWriter, r *http.Request) {
	ctx, owner := r.Context(), currentUser(r.Context()).ID
	next := safeNext(r.PostForm.Get("next"))
	var err error
	var message string
	switch r.PathValue("answer") {
	case "different":
		message = "Imvault won't show those as copies again."
		err = s.store.MarkDifferent(ctx, owner, r.PostForm.Get("file"), r.PostForm["with"])
	case "fine":
		message = "Imvault won't list that photo as blurry again."
		err = s.store.MarkFine(ctx, owner, r.PostForm.Get("file"))
	case "forget-different":
		message = "Every photo that looks alike is listed again."
		err = s.store.ForgetDifferent(ctx, owner)
	case "forget-fine":
		message = "Every blurry photo is listed again."
		err = s.store.ForgetFine(ctx, owner)
	default:
		s.notFound(w, r, "Page not found.")
		return
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r, "Photo not found.")
	case errors.Is(err, store.ErrConflict):
		s.fail(w, r, http.StatusBadRequest, "Choose a photo and at least one other from the same set.")
	case err != nil:
		s.log.Error("save an answer about photos", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Your answer couldn't be saved. Please try again.")
	default:
		if next == "" {
			next = "/duplicates"
		}
		s.redirectFlash(w, r, next, flashNotice, message)
	}
}

// measurePhoto records how a photo looks. Nothing depends on it, so a failure
// is only logged: the background pass tries again.
func (s *Server) measurePhoto(ctx context.Context, p store.PreviewToMeasure, preview []byte) error {
	look, err := photolook.Measure(preview)
	if err != nil {
		// The empty look says that it was tried.
		s.log.Debug("measure photo", "sha256", p.SHA256, "error", err)
	}
	return s.store.SavePhotoLook(ctx, p, look)
}

// measureLoop looks at photos that were stored before Imvault did this, or
// whose preview was made again, until ctx is canceled.
func (s *Server) measureLoop(ctx context.Context) {
	interval := s.cfg.CleanupInterval
	if interval <= 0 {
		interval = 15 * time.Minute
	}
	rest := func(worked time.Duration) bool {
		// Work a quarter of the time at most, so that pages stay quick.
		return sleep(ctx, max(3*worked, 20*time.Millisecond))
	}
	for {
		if n, err := s.measureStored(ctx, rest); err != nil && ctx.Err() == nil {
			s.log.Warn("measure photos: some are left for later", "error", err)
		} else if n > 0 {
			s.log.Info("measured photos for lookalikes and blur", "count", n)
		}
		if !sleep(ctx, interval) {
			return
		}
	}
}

// sleep waits and reports whether ctx is still alive.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// measureStored measures every waiting photo once, one at a time. Each result
// is saved at once, so a restart goes on where it stopped.
func (s *Server) measureStored(ctx context.Context, rest func(time.Duration) bool) (measured int, err error) {
	after, failed := "", 0
	for {
		batch, listErr := s.store.PreviewsToMeasure(ctx, after, measureBatch)
		if listErr != nil {
			return measured, listErr
		}
		for _, p := range batch {
			after = p.SHA256
			start := time.Now()
			if one := s.measureOne(ctx, p); one != nil {
				err = one
				if failed++; failed == maxMeasureFailures {
					return measured, err
				}
			} else {
				measured++
				failed = 0
			}
			if !rest(time.Since(start)) {
				return measured, ctx.Err()
			}
		}
		if len(batch) < measureBatch {
			return measured, err
		}
	}
}

func (s *Server) measureOne(ctx context.Context, p store.PreviewToMeasure) error {
	src, err := s.objects.Open(ctx, p.PreviewKey)
	if err != nil {
		return fmt.Errorf("open preview %s: %w", p.PreviewKey, err)
	}
	defer s.closeLogged(src, "preview")
	raw, err := io.ReadAll(io.LimitReader(src, maxPreviewBytes+1))
	if err != nil {
		return fmt.Errorf("read preview %s: %w", p.PreviewKey, err)
	}
	if len(raw) > maxPreviewBytes {
		raw = nil // too large to measure, now or later
	}
	return s.measurePhoto(ctx, p, raw)
}
