// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/airencracken/comfylib/ui"

	"imvault/internal/models"
	"imvault/internal/store"
)

// albumFileLimit caps how many candidates the "add files" picker shows.
const albumFileLimit = 120

// maxAlbumAddFiles caps how many files one request may add to an album, the
// same cap as the gallery's bulk actions. Each file is looked up and checked
// on its own, so without it one form could hold the database for minutes.
const maxAlbumAddFiles = store.MaxBulkTagFiles

func tooManyAlbumFiles() string {
	return fmt.Sprintf("Add at most %d files at a time.", maxAlbumAddFiles)
}

// uniqueFileRefs trims the file ids a request names and drops blanks and
// repeats, so a file named twice is added, and counted, once.
func uniqueFileRefs(refs []string) []string {
	seen := make(map[string]bool, len(refs))
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, ref)
	}
	return out
}

// handleAlbumsPage lists the signed-in user's albums, plus the ones somebody
// else made that they can see.
func (s *Server) handleAlbumsPage(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())

	albums, err := s.store.AlbumsByUserWithVisibleCounts(r.Context(), user.ID)
	if err != nil {
		s.log.Error("albums page: list", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	// Albums other people made that this account may see. Without this a
	// shared album would only be reachable by being handed its link, which is
	// not a collection a group can actually use.
	shared, err := s.store.AlbumsVisibleTo(r.Context(), user.ID)
	if err != nil {
		s.log.Error("albums page: visible to viewer", "error", err)
	}

	ids := make([]int64, 0, len(albums)+len(shared))
	for _, album := range albums {
		ids = append(ids, album.ID)
	}
	for _, album := range shared {
		ids = append(ids, album.ID)
	}
	previews, err := s.store.AlbumCollages(r.Context(), user.ID, ids)
	if err != nil {
		s.log.Error("albums page: album previews", "error", err)
	}

	noStore(w)
	s.renderPage(w, r, http.StatusOK, "albums", albumsView{
		base:   s.base(r, "Albums"),
		Albums: albums,
		Shared: shared,
		Covers: albumCovers(previews, albums, shared),
		Levels: models.VisibilityLevels(),
		Access: models.AlbumAccessLevels(),
	})
}

// albumCovers pairs each album with its preview thumbnails through Comfylib's
// shared collage. Previews may be nil when they could not be read, in which
// case every album with files gets a plain cover rather than one claiming it
// is empty. FileCount is already limited to what the viewer can see, so the
// "+N" badge never counts a file the viewer could not open.
func albumCovers(previews map[int64][]string, lists ...[]*models.Album) map[int64]ui.Collage {
	covers := make(map[int64]ui.Collage)
	for _, list := range lists {
		for _, album := range list {
			covers[album.ID] = ui.NewCollage(previews[album.ID], album.FileCount, "No photos yet")
		}
	}
	return covers
}

// albumVisibilityError reports combinations that cannot do anything.
//
// A shared album that only its owner can see is not shared with anybody, so it
// is refused rather than stored and left for the next person to wonder about.
func albumVisibilityError(visibility models.Visibility, access models.AlbumAccess) string {
	if access.Shared() && visibility == models.VisibilityPrivate {
		return "A shared album has to be visible to members, or nobody could find it."
	}
	return ""
}

// handleAlbumCreate creates an album and navigates to it.
func (s *Server) handleAlbumCreate(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())

	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		s.redirectFlash(w, r, "/albums", flashError, "An album needs a title.")
		return
	}

	visibility := models.ParseVisibility(r.FormValue("visibility"))
	access := models.ParseAlbumAccess(r.FormValue("access"))
	if message := albumVisibilityError(visibility, access); message != "" {
		s.redirectFlash(w, r, "/albums", flashError, message)
		return
	}

	album, err := s.store.CreateAlbum(r.Context(), user.ID, store.AlbumInput{
		Title:       title,
		Description: strings.TrimSpace(r.FormValue("description")),
		Visibility:  visibility,
		Access:      access,
	})
	if err != nil {
		s.log.Error("create album", "error", err)
		s.redirectFlash(w, r, "/albums", flashError, "Could not create the album.")
		return
	}

	if access.Shared() {
		s.log.Info("shared album created", "album", album.ID, "owner", user.ID)
	}

	if isHTMX(r) {
		hxRedirect(w, "/a/"+album.Slug)
		return
	}
	http.Redirect(w, r, "/a/"+album.Slug, http.StatusSeeOther)
}

// handleAlbumUpdate changes an album's title, description and levels. It is the
// owner's, and only the owner's, to change.
func (s *Server) handleAlbumUpdate(w http.ResponseWriter, r *http.Request) {
	album, ok := s.loadAdministerableAlbum(w, r)
	if !ok {
		return
	}

	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "That form couldn't be read. Please try again.")
		return
	}

	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		s.redirectFlash(w, r, "/a/"+album.Slug, flashError, "An album needs a title.")
		return
	}

	visibility := models.ParseVisibility(r.FormValue("visibility"))
	access := models.ParseAlbumAccess(r.FormValue("access"))
	if message := albumVisibilityError(visibility, access); message != "" {
		s.redirectFlash(w, r, "/a/"+album.Slug, flashError, message)
		return
	}

	if err := s.store.UpdateAlbum(r.Context(), album.ID, store.AlbumInput{
		Title:       title,
		Description: strings.TrimSpace(r.FormValue("description")),
		Visibility:  visibility,
		Access:      access,
	}); err != nil {
		s.log.Error("update album", "id", album.ID, "error", err)
		s.redirectFlash(w, r, "/a/"+album.Slug, flashError, "Could not save the album.")
		return
	}

	s.log.Info("album updated", "album", album.ID, "actor", currentUser(r.Context()).ID,
		"visibility", string(visibility), "access", string(access))
	s.redirectFlash(w, r, "/a/"+album.Slug, flashNotice, "Album saved.")
}

// handleAlbumPage shows an album to its owner or, when shared, to anyone it is
// visible to.
func (s *Server) handleAlbumPage(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")

	album, err := s.store.AlbumBySlugUncounted(r.Context(), slug)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w, r, "No album by that name.")
			return
		}
		s.log.Error("album page: lookup", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	user := currentUser(r.Context())
	isOwner := canAdministerAlbum(user, album)
	canContribute := canContributeToAlbum(user, album)
	if !canViewAlbum(user, album) {
		s.notFound(w, r, "No album by that name.")
		return
	}

	// The album gates the page; each file is still listed at its own level, so
	// a private file in a shared album stays private to its owner.
	filter := albumFilesForViewer(album.ID, user)

	total, err := s.store.CountFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("album page: count files", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	page, pager := pagination(r, total)
	filter.Limit = defaultPageSize
	filter.Offset = (page - 1) * defaultPageSize

	files, err := s.store.ListFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("album page: list files", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	if r.URL.Query().Get("view") == "contact-sheet" {
		noStore(w)
		s.renderPage(w, r, http.StatusOK, "contact_sheet", contactSheetView{
			base: s.base(r, album.Title+" contact sheet"), Album: album, Files: files,
			Pagination: pager, Back: albumPagePath("/a/"+album.Slug, page),
		})
		return
	}

	removePath := albumPagePath("/a/"+album.Slug+"/files/%s/delete", page)
	grid := s.grid(r, files, isOwner, false, removePath, "No photos or clips to show.")
	grid.ReadingList = albumPagePath("/a/"+album.Slug, page)
	if !isOwner && canContribute {
		// A contributor may take their own files out again, and only their own:
		// removing somebody else's stays with the owner, which is where the
		// moderation work will build on.
		owner := user.ID
		grid.RemovableOwner = &owner
	}
	if album.Access.Shared() {
		// Attribution is the point of a shared album: whose screenshot is this.
		grid.ShowOwner = true
	}

	links, err := s.store.AlbumDiscussions(r.Context(), album.ID)
	if err != nil {
		s.fail(w, r, 500, "Something went wrong on our side. Please try again.")
		return
	}
	view := albumView{
		Discussions: links, DiscussionEnabled: s.cfg.WitmootURL != "", DiscussionOwner: ownsAlbum(user, album),
		base:          s.base(r, album.Title),
		Album:         album,
		IsOwner:       isOwner,
		CanContribute: canContribute,
		Grid:          grid,
		Pagination:    pager,
		Levels:        models.VisibilityLevels(),
		Access:        models.AlbumAccessLevels(),
	}

	view.ReportForm = s.albumReportForm(r, user, album)

	if canContribute {
		view.Available = s.albumPicker(r, user.ID, album.ID)
	}
	if isOwner {
		if err := s.addAlbumOwnerControls(r, album, &view); err != nil {
			s.log.Error("album page: share links", "error", err)
			s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
			return
		}
		noStore(w)
	}

	s.renderPage(w, r, http.StatusOK, "album", view)
}

func (s *Server) albumPicker(r *http.Request, userID, albumID int64) fileCardsView {
	files, err := s.store.ListFiles(r.Context(), store.FileQuery{
		OwnerID:        &userID,
		OutsideAlbumID: &albumID,
		Limit:          albumFileLimit,
	})
	empty := "There are no photos or clips in your gallery to add."
	if err != nil {
		s.log.Error("album page: candidates", "error", err)
		empty = "Your gallery couldn't be loaded. Try again in a moment."
	}
	return s.grid(r, files, false, true, "", empty)
}

// handleAlbumDelete removes an album, leaving its files in place.
func (s *Server) handleAlbumDelete(w http.ResponseWriter, r *http.Request) {
	album, ok := s.loadDeletableAlbum(w, r)
	if !ok {
		return
	}

	if err := s.store.DeleteAlbum(r.Context(), album.ID); err != nil {
		s.log.Error("delete album", "id", album.ID, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The album couldn't be deleted. Please try again.")
		return
	}
	s.recordAlbumRemoval(r.Context(), currentUser(r.Context()), album, "")

	if isHTMX(r) {
		hxRedirect(w, "/albums")
		return
	}
	s.redirectFlash(w, r, "/albums", flashNotice, "Album deleted.")
}

// handleAlbumAddFiles links selected files into the album.
//
// A contributor may only add their own files. The album decides who may add,
// never whose files may be added.
func (s *Server) handleAlbumAddFiles(w http.ResponseWriter, r *http.Request) {
	album, ok := s.loadContributableAlbum(w, r)
	if !ok {
		return
	}

	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "That form couldn't be read. Please try again.")
		return
	}

	refs := uniqueFileRefs(r.Form["files"])
	if len(refs) > maxAlbumAddFiles {
		s.redirectFlash(w, r, "/a/"+album.Slug, flashError, tooManyAlbumFiles())
		return
	}

	user := currentUser(r.Context())
	added, closed := 0, 0

	for _, fileID := range refs {
		file, err := s.store.FileByID(r.Context(), fileID)
		if err != nil {
			continue // vanished or bogus id
		}
		if !ownsFile(user, file) {
			continue // never let one user file another's uploads
		}
		if err := s.store.AddFileToAlbum(r.Context(), album.ID, file.ID); err != nil {
			s.log.Error("add file to album", "album", album.ID, "file", file.ID, "error", err)
			continue
		}
		added++
		// A private file is in the album but only its owner will see it there.
		// Saying so beats letting the contributor assume everybody can.
		if file.Visibility.IsPrivate() {
			closed++
		}
	}

	notice := "Album updated."
	switch {
	case added == 1:
		notice = "1 file added."
	case added > 1:
		notice = fmt.Sprintf("%d files added.", added)
	}
	switch {
	case closed == 1:
		notice += " It is private, so only you will see it in this album."
	case closed > 1:
		notice += fmt.Sprintf(" %d of them are private, so only you will see them in this album.", closed)
	}

	if isHTMX(r) {
		hxRedirect(w, "/a/"+album.Slug)
		return
	}
	s.redirectFlash(w, r, "/a/"+album.Slug, flashNotice, notice)
}

// handleAlbumRemoveFile unlinks a file from the album.
//
// The owner may remove anything. A contributor may take back their own file,
// and only their own: removing somebody else's is the owner's call, which is
// where moderation will build on.
func (s *Server) handleAlbumRemoveFile(w http.ResponseWriter, r *http.Request) {
	album, ok := s.loadContributableAlbum(w, r)
	if !ok {
		return
	}

	user := currentUser(r.Context())
	fileID := r.PathValue("fileID")

	if !canDeleteAlbum(user, album) {
		file, err := s.store.FileByID(r.Context(), fileID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if file.UserID == nil || *file.UserID != user.ID {
			s.fail(w, r, http.StatusForbidden, "You don't have permission to do that.")
			return
		}
	}

	if err := s.store.RemoveFileFromAlbum(r.Context(), album.ID, fileID); err != nil {
		s.log.Error("remove file from album", "album", album.ID, "file", fileID, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The album couldn't be updated. Please try again.")
		return
	}

	destination := albumPagePath("/a/"+album.Slug, queryInt(r, "page", 1))
	if isHTMX(r) {
		hxRedirect(w, destination)
		return
	}
	s.redirectFlash(w, r, destination, flashNotice, "Removed from album.")
}

func albumPagePath(path string, page int) string {
	if page > 1 {
		return path + "?page=" + strconv.Itoa(page)
	}
	return path
}

// albumByRef resolves an album reference: a numeric id or a slug.
func (s *Server) albumByRef(ctx context.Context, ref string) (*models.Album, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, store.ErrNotFound
	}

	if id, convErr := strconv.ParseInt(ref, 10, 64); convErr == nil {
		return s.store.AlbumByID(ctx, id)
	}
	return s.store.AlbumBySlug(ctx, ref)
}

// ownedAlbum resolves an album the caller may administer. A missing album and
// one belonging to somebody else are reported identically, so the API cannot be
// used to probe for other people's albums.
func (s *Server) ownedAlbum(ctx context.Context, user *models.User, ref string) (*models.Album, error) {
	album, err := s.albumByRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	if !canAdministerAlbum(user, album) {
		return nil, store.ErrNotFound
	}
	return album, nil
}

// contributableAlbum resolves an album the caller may add their own files to,
// which on a shared album is any account that can see it. It is reported the
// same way ownedAlbum reports a miss, for the same reason.
func (s *Server) contributableAlbum(ctx context.Context, user *models.User, ref string) (*models.Album, error) {
	album, err := s.albumByRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	if !canContributeToAlbum(user, album) {
		return nil, store.ErrNotFound
	}
	return album, nil
}

// loadAlbum resolves {slug} to an album. A missing album and one the caller may
// not touch are reported identically by the callers, so the routes cannot be
// used to probe for other people's albums.
func (s *Server) loadAlbum(w http.ResponseWriter, r *http.Request) (*models.Album, bool) {
	album, err := s.store.AlbumBySlugUncounted(r.Context(), r.PathValue("slug"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return nil, false
		}
		s.log.Error("load album", "slug", r.PathValue("slug"), "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return nil, false
	}
	return album, true
}

// loadAdministerableAlbum enforces ownership. Title, description, visibility
// and deletion are the owner's and the administrators'.
func (s *Server) loadAdministerableAlbum(w http.ResponseWriter, r *http.Request) (*models.Album, bool) {
	album, ok := s.loadAlbum(w, r)
	if !ok {
		return nil, false
	}
	if !canAdministerAlbum(currentUser(r.Context()), album) {
		s.fail(w, r, http.StatusForbidden, "You don't have permission to do that.")
		return nil, false
	}
	return album, true
}

// loadDeletableAlbum enforces the right to remove an album, which a moderator
// has for anybody's content.
func (s *Server) loadDeletableAlbum(w http.ResponseWriter, r *http.Request) (*models.Album, bool) {
	album, ok := s.loadAlbum(w, r)
	if !ok {
		return nil, false
	}
	if !canDeleteAlbum(currentUser(r.Context()), album) {
		s.fail(w, r, http.StatusForbidden, "You don't have permission to do that.")
		return nil, false
	}
	return album, true
}

// loadContributableAlbum enforces the right to add files, which a shared album
// grants to any account that can see it.
func (s *Server) loadContributableAlbum(w http.ResponseWriter, r *http.Request) (*models.Album, bool) {
	album, ok := s.loadAlbum(w, r)
	if !ok {
		return nil, false
	}
	if !canContributeToAlbum(currentUser(r.Context()), album) {
		s.fail(w, r, http.StatusForbidden, "You don't have permission to do that.")
		return nil, false
	}
	return album, true
}

// albumReportForm offers reporting to a signed-in member looking at somebody
// else's album. A moderator can remove it instead, and an owner has Delete.
func (s *Server) albumReportForm(r *http.Request, user *models.User, album *models.Album) *reportFormView {
	if user == nil || ownsAlbum(user, album) || canModerateContent(user) {
		return nil
	}
	return &reportFormView{
		base:       s.base(r, album.Title),
		Kind:       "album",
		TargetKind: models.TargetAlbum,
		TargetID:   album.Slug,
		Reasons:    models.ReportReasons(),
	}
}

// addAlbumOwnerControls adds what only the album's administrators see: the
// cover control on each tile and the share link panel.
func (s *Server) addAlbumOwnerControls(r *http.Request, album *models.Album, view *albumView) error {
	cover, err := s.store.AlbumCoverID(r.Context(), album.ID)
	if err != nil {
		s.log.Error("album page: cover", "error", err)
	}
	view.Grid.CoverURL, view.Grid.CoverID = "/a/"+album.Slug+"/cover", cover
	view.Links, err = s.albumLinks(r, album)
	if err != nil {
		return err
	}
	view.FolkweaveShare = s.folkweaveShare(view)
	return nil
}

// handleAlbumCover pins a file in the album as its cover, or clears the pin.
// Only the owner and administrators choose an album's cover.
func (s *Server) handleAlbumCover(w http.ResponseWriter, r *http.Request) {
	album, ok := s.loadAdministerableAlbum(w, r)
	if !ok {
		return
	}
	file := strings.TrimSpace(r.FormValue("file"))
	if err := s.store.SetAlbumCover(r.Context(), album.ID, file); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.fail(w, r, http.StatusUnprocessableEntity, "Only a photo or clip in this album can be its cover.")
			return
		}
		s.log.Error("album cover", "album", album.ID, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The cover couldn't be changed. Please try again.")
		return
	}
	target := "/a/" + album.Slug
	if file != "" {
		target += "#file-" + file
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
