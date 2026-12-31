// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/airencracken/comfylib/navigation"

	"imvault/internal/models"
	"imvault/internal/store"
)

// notFound renders the shared 404 page.
func (s *Server) notFound(w http.ResponseWriter, r *http.Request, message string) {
	s.fail(w, r, http.StatusNotFound, message)
}

// handleGallery lists the signed-in user's own uploads.
func (s *Server) handleGallery(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())
	query := r.URL.Query().Get("q")

	filter := store.FileQuery{
		OwnerID: &user.ID,
		Search:  query,
	}
	dates, err := applyLibraryDates(r.URL.Query(), &filter)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, sentence(err.Error()))
		return
	}
	photos, err := s.applyPhotoFilters(r, &filter)
	if err != nil {
		s.log.Error("gallery: search in photos", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	total, err := s.store.CountFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("gallery: count", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	page, pg := pagination(r, total)
	filter.Limit = defaultPageSize
	filter.Offset = (page - 1) * defaultPageSize

	files, err := s.store.ListFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("gallery: list", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	s.hintPhotos(r, &photos, filter, dates)
	grid := s.grid(r, files, true, true, "", galleryEmpty(query, dates, photos))
	grid.SelectionForm = "bulk-tags"
	grid.ShowTaken = true
	grid.DetailQuery = "?" + galleryQuery(query, dates, photos, page, true).Encode()
	years, err := s.galleryYears(r.Context(), user.ID, dates.Year)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Photo dates couldn't be loaded. Please try again.")
		return
	}
	var memories []onThisDayGroup
	if page == 1 && query == "" && dates.Year == "" && dates.Sort != "taken" && !photos.Faces {
		memories = s.onThisDay(r, user)
	}
	s.renderPage(w, r, http.StatusOK, "gallery", galleryView{
		OnThisDay:  memories,
		base:       s.base(r, "Your gallery"),
		Grid:       grid,
		Groups:     groupGallery(grid, dates),
		Query:      query,
		Pagination: pg,
		Dates:      dates,
		Photos:     photos,
		Years:      years,
		Albums:     s.contributableAlbums(r, user),
	})
}

// galleryYears lists the years to choose from, latest first, with the chosen
// one even when no photo is from it.
func (s *Server) galleryYears(ctx context.Context, owner int64, chosen string) ([]string, error) {
	years, err := s.store.CaptureYears(ctx, owner)
	if err != nil {
		return nil, err
	}
	if chosen != "" && chosen != "unknown" && !slices.Contains(years, chosen) {
		years = append(years, chosen)
		slices.Sort(years)
		slices.Reverse(years)
	}
	return years, nil
}

// galleryEmpty says why the gallery lists nothing.
func galleryEmpty(query string, dates libraryDates, photos photoFilters) string {
	switch {
	case photos.Shows:
		return "No photo here looks like that. Try other words."
	case len(photos.Hint) > 0:
		return "Nothing matches by name, description, tag or ID."
	case query != "" || dates.Year != "" || photos.Faces:
		return "No photos or clips match these filters."
	}
	return "You have not uploaded anything yet."
}

// handleRecent shows what the instance has shared, newest first.
//
// This is the page that makes having an account worth something. Before it,
// signing in led straight to your own uploads and never showed anybody else's,
// so an instance was a set of personal vaults sharing a disk. Everything here
// is filtered through the visibility predicate: public, plus what members may
// see, plus the viewer's own.
func (s *Server) handleRecent(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())

	filter := store.FileQuery{VisibleTo: &user.ID}

	total, err := s.store.CountFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("recent: count", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	page, pg := pagination(r, total)
	filter.Limit = defaultPageSize
	filter.Offset = (page - 1) * defaultPageSize

	files, err := s.store.ListFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("recent: list", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	grid := s.feedGrid(r, files, "Nothing has been shared yet.")
	grid.ReadingList = r.URL.RequestURI()
	s.renderPage(w, r, http.StatusOK, "recent", recentView{
		base:       s.base(r, "Recently shared"),
		Grid:       grid,
		Pagination: pg,
	})
}

// handleFilePage shows a single image with its metadata and controls.
func (s *Server) handleFilePage(w http.ResponseWriter, r *http.Request) {
	file, ok := s.lookupVisibleFile(w, r)
	if !ok {
		return
	}
	s.refreshFileDetails(r.Context(), file)

	user := currentUser(r.Context())

	view := fileView{
		base:      s.base(r, file.OriginalName),
		File:      file,
		IsOwner:   canChangeFile(user, file),
		CanDelete: canDeleteFile(user, file),
		ShareURL:  s.absoluteURL(r, "/f/"+file.ID),
		RawURL:    s.absoluteURL(r, "/f/"+file.ID+"/raw"),
		TagsFragment: tagsFragmentView{
			base:    s.base(r, file.OriginalName),
			File:    file,
			Tags:    file.Tags,
			CanEdit: canChangeFile(user, file),
		},
	}
	view.Gallery = s.galleryNavigation(r, user, file)
	origin := navigation.Return(r.URL.Query())
	if view.Gallery.Back == "" {
		view.Gallery = s.albumNavigation(r, user, file, origin)
	}
	view.Back, view.BackLabel = photoListReturn(origin, file.ID)
	view.DuplicateReview = ownsFile(user, file) && view.Back != "" && duplicateListPath.MatchString(origin.Path)

	if user != nil {
		if file.UserID != nil {
			var err error
			view.OwnerProfile, err = s.store.MemberProfile(r.Context(), *file.UserID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				s.avatarError(w, r, err)
				return
			}
		}
		favorite, err := s.store.IsFavorite(r.Context(), user.ID, file.ID)
		if err != nil {
			s.log.Error("file page: favorite", "error", err)
			s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
			return
		}
		view.Favorited = favorite
	}

	// Reporting is for a signed-in member looking at somebody else's upload. A
	// moderator can remove it instead, and an owner has Delete.
	if user != nil && !ownsFile(user, file) && !canModerateContent(user) {
		view.ReportForm = &reportFormView{
			base:       s.base(r, file.OriginalName),
			Kind:       "image",
			TargetKind: models.TargetFile,
			TargetID:   file.ID,
			Reasons:    models.ReportReasons(),
		}
	}

	view.Similar = s.offersSimilar(r.Context(), user, file)
	view.Details = s.detailsFor(r.Context(), file, user)

	if view.IsOwner {
		albums, err := s.store.AlbumsForFile(r.Context(), file.ID)
		if err != nil {
			s.log.Error("file page: albums for file", "error", err)
		}
		view.Albums = albums
	}

	s.renderPage(w, r, http.StatusOK, "file", view)
}

// handleShortLink redirects the short share URL to the canonical page.
func (s *Server) handleShortLink(w http.ResponseWriter, r *http.Request) {
	file, ok := s.lookupVisibleFile(w, r)
	if !ok {
		return
	}
	http.Redirect(w, r, "/f/"+file.ID, http.StatusSeeOther)
}

// handleTagsPage lists every tag in use that the viewer can actually see.
func (s *Server) handleTagsPage(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())

	tags, err := s.store.ListTags(r.Context(), userIDPtr(user), 200)
	if err != nil {
		s.log.Error("tags page: list", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	view := tagsView{
		base: s.base(r, "Tags"),
		Tags: tags,
	}
	if user != nil {
		view.ViewerID = user.ID
	}

	s.renderPage(w, r, http.StatusOK, "tags", view)
}

// handleTagPage lists the files carrying one account's tag.
//
// Tags are addressed as /tags/{username}/{slug}, because the slug alone is only
// unique within an account.
func (s *Server) handleTagPage(w http.ResponseWriter, r *http.Request) {
	viewer := userIDPtr(currentUser(r.Context()))

	// The owner segment is a username, or the reserved "~" for the shared
	// namespace that anonymous uploads are tagged in.
	ownerSegment := r.PathValue("username")
	var ownerID *int64

	if ownerSegment != models.AnonymousTagOwner {
		owner, err := s.store.UserByUsername(r.Context(), ownerSegment)
		if err != nil {
			s.notFound(w, r, "No tag by that name.")
			return
		}
		ownerID = &owner.ID
	}

	tag, err := s.store.TagBySlugInNamespace(r.Context(), ownerID, r.PathValue("slug"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w, r, "No tag by that name.")
			return
		}
		s.log.Error("tag page: lookup", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	// The tag may exist but label nothing this viewer can see; that must look
	// exactly like a tag that does not exist.
	visible, err := s.store.CountTagVisibleTo(r.Context(), tag.ID, viewer)
	if err != nil {
		s.log.Error("tag page: count", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	if visible == 0 {
		s.notFound(w, r, "No tag by that name.")
		return
	}
	tag.Count = visible

	tagID := tag.ID
	filter := store.FileQuery{TagID: &tagID}
	if viewer != nil {
		filter.VisibleTo = viewer
	} else {
		filter.PublicOnly = true
	}

	total, err := s.store.CountFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("tag page: count files", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	page, pg := pagination(r, total)
	filter.Limit = defaultPageSize
	filter.Offset = (page - 1) * defaultPageSize

	files, err := s.store.ListFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("tag page: list", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	s.renderPage(w, r, http.StatusOK, "tag", tagPageView{
		base:       s.base(r, "#"+tag.Name),
		Tag:        tag,
		Grid:       s.grid(r, files, false, false, "", "Nothing carries this tag yet."),
		Pagination: pg,
	})
}

// lookupVisibleFile resolves the {id} path value, enforcing visibility and
// retention. It writes the error response itself and reports whether the
// caller should continue.
func (s *Server) lookupVisibleFile(w http.ResponseWriter, r *http.Request) (file *models.File, ok bool) {
	id := r.PathValue("id")

	f, err := s.store.FileByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w, r, "That file does not exist.")
			return nil, false
		}
		s.log.Error("lookup file", "id", id, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return nil, false
	}

	// An expired upload is gone even if the reaper has not run yet.
	if f.Expired(time.Now()) {
		s.renderPage(w, r, http.StatusGone, "notfound", errorView{
			base:    s.base(r, "Expired"),
			Code:    "410",
			Message: "This upload has expired and been removed.",
		})
		return nil, false
	}

	if !canViewFile(currentUser(r.Context()), f) {
		// Do not reveal that a private file exists.
		s.notFound(w, r, "That file does not exist.")
		return nil, false
	}

	return f, true
}

// onThisDay finds the owner's photos from today's date in earlier years, by
// the owner's own calendar. It shows nothing, rather than an error, if the
// photos cannot be read: it is a nicety on top of the gallery.
func (s *Server) onThisDay(r *http.Request, user *models.User) []onThisDayGroup {
	// A hidden strip comes back with no files, so there is nothing to group.
	memories, err := s.memories(r, user)
	if err != nil {
		s.log.Error("gallery: on this day", "error", err)
		return nil
	}
	return groupOnThisDay(memories.Files, memories.Today.Year())
}

// memoriesResult is what "On this day" found for an account.
type memoriesResult struct {
	Enabled bool
	// Today is the account's own calendar date, in its display timezone.
	Today time.Time
	Files []*models.File
}

// memories reads the account's preference and, when it is on, the photos from
// today's date in earlier years by the account's own calendar. The gallery
// and the API share it so they always agree.
func (s *Server) memories(r *http.Request, user *models.User) (memoriesResult, error) {
	location, err := time.LoadLocation(preferredTimezone(r))
	if err != nil {
		location = time.UTC
	}
	result := memoriesResult{Today: time.Now().In(location)}
	result.Enabled, err = s.store.OnThisDayEnabled(r.Context(), user.ID)
	if err != nil || !result.Enabled {
		return result, err
	}
	result.Files, err = s.store.OnThisDay(r.Context(), user.ID, result.Today)
	return result, err
}

// groupOnThisDay splits photos, newest year first, into one group per year.
// Files without a readable year are left out.
func groupOnThisDay(files []*models.File, thisYear int) []onThisDayGroup {
	var groups []onThisDayGroup
	for _, f := range files {
		if len(f.TakenAt) < 4 {
			continue
		}
		year, err := strconv.Atoi(f.TakenAt[:4])
		if err != nil || year >= thisYear || year < 1 {
			continue
		}
		if n := len(groups); n == 0 || groups[n-1].Year != year {
			groups = append(groups, onThisDayGroup{Year: year, YearsAgo: thisYear - year})
		}
		groups[len(groups)-1].Files = append(groups[len(groups)-1].Files, f)
	}
	return groups
}

// handleOnThisDayPreference turns the gallery's "On this day" strip on or off.
func (s *Server) handleOnThisDayPreference(w http.ResponseWriter, r *http.Request) {
	values := r.PostForm["on_this_day"]
	if len(values) > 1 || len(values) == 1 && values[0] != "1" {
		s.fail(w, r, http.StatusUnprocessableEntity, "Choose whether to show On this day.")
		return
	}
	on := len(values) == 1
	if err := s.store.SetOnThisDay(r.Context(), currentUser(r.Context()).ID, on); err != nil {
		s.log.Error("on this day preference", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The preference couldn't be saved. Please try again.")
		return
	}
	target, notice := "/settings/account#library", "On this day is on."
	if !on {
		notice = "On this day is hidden. You can turn it back on from your account."
		if r.FormValue("from") == "gallery" {
			target = "/gallery"
		}
	}
	s.redirectFlash(w, r, target, flashNotice, notice)
}
