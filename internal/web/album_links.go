// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/comfylib/ui"

	"imvault/internal/models"
	"imvault/internal/sharelinks"
	"imvault/internal/store"
)

var shareLinkKey = ctxKey{"shareLink"}

// viaShareLink reports whether the request is a share link guest's.
func viaShareLink(ctx context.Context) bool {
	_, ok := ctx.Value(shareLinkKey).(*models.AlbumLink)
	return ok
}

// albumLinkRow is one share link as the owner sees it.
type albumLinkRow struct {
	Link   *models.AlbumLink
	Status string // "working", "expired" or "revoked"
}

type albumLinksView struct {
	base
	Album   *models.Album
	Rows    []albumLinkRow
	Working int
	// NewURL is the link just made. It is shown once.
	NewURL  string
	Error   string
	Label   string
	Days    int
	Choices []int
	Max     int
	// AllowDownload keeps the box ticked when a form comes back with an
	// error.
	AllowDownload bool
}

// albumLinkForm is what the owner typed into the share link form, kept so a
// form that comes back with an error still holds it.
type albumLinkForm struct {
	Label         string
	Days          int
	AllowDownload bool
}

func albumLinkRows(links []*models.AlbumLink, now time.Time) ([]albumLinkRow, int) {
	rows := make([]albumLinkRow, 0, len(links))
	working := 0
	for _, link := range links {
		status := "working"
		switch {
		case link.RevokedAt != nil:
			status = "revoked"
		case link.Expired(now):
			status = "expired"
		default:
			working++
		}
		rows = append(rows, albumLinkRow{Link: link, Status: status})
	}
	return rows, working
}

// albumLinks builds the owner's share link panel.
func (s *Server) albumLinks(r *http.Request, album *models.Album) (*albumLinksView, error) {
	links, err := s.store.AlbumLinks(r.Context(), album.ID)
	if err != nil {
		return nil, err
	}
	rows, working := albumLinkRows(links, time.Now())
	return &albumLinksView{
		base: s.base(r, album.Title+" share links"), Album: album, Rows: rows, Working: working,
		Days: int(sharelinks.DefaultLifetime / (24 * time.Hour)), Choices: sharelinks.Choices(), Max: sharelinks.MaxActivePerAlbum,
	}, nil
}

// renderAlbumLinks answers a change to the share links: the panel alone over
// htmx, or a page holding it without JavaScript.
func (s *Server) renderAlbumLinks(w http.ResponseWriter, r *http.Request, album *models.Album, status int, newURL, problem string, form albumLinkForm) {
	noStore(w)
	view, err := s.albumLinks(r, album)
	if err != nil {
		s.log.Error("album links: list", "album", album.ID, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	view.NewURL, view.Error = newURL, problem
	if problem != "" {
		view.Label, view.Days, view.AllowDownload = form.Label, form.Days, form.AllowDownload
	}
	if isHTMX(r) {
		s.renderPartialStatus(w, r, status, "album_links_panel", view)
		return
	}
	s.renderPage(w, r, status, "album_links", view)
}

// handleAlbumLinkCreate makes a share link for an album its owner or an
// administrator controls.
func (s *Server) handleAlbumLinkCreate(w http.ResponseWriter, r *http.Request) {
	album, ok := s.loadAdministerableAlbum(w, r)
	if !ok {
		return
	}
	form, lifetime, problem := readAlbumLinkForm(r)
	if problem != "" {
		s.renderAlbumLinks(w, r, album, http.StatusUnprocessableEntity, "", problem, form)
		return
	}
	created, full, err := s.createAlbumLink(r, album, form, lifetime)
	if errors.Is(err, store.ErrTooManyLinks) {
		s.renderAlbumLinks(w, r, album, http.StatusConflict, "",
			fmt.Sprintf("This album already has %d working links. Revoke one to make another.", sharelinks.MaxActivePerAlbum), form)
		return
	}
	if err != nil {
		s.log.Error("album links: create", "album", album.ID, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The link couldn't be made. Please try again.")
		return
	}
	s.log.Info("album share link created", "actor", created.CreatedBy, "album", album.ID, "link", created.ID,
		"prefix", created.Prefix, "download", created.AllowDownload)
	s.renderAlbumLinks(w, r, album, http.StatusOK, s.absoluteURL(r, "/s/"+full), "", albumLinkForm{})
}

// readAlbumLinkForm reads and checks the share link form, returning the
// lifetime it asks for or what is wrong with it.
func readAlbumLinkForm(r *http.Request) (albumLinkForm, time.Duration, string) {
	form := albumLinkForm{
		Label:         strings.TrimSpace(r.FormValue("label")),
		AllowDownload: r.FormValue("allow_download") != "",
	}
	var err error
	if raw := strings.TrimSpace(r.FormValue("days")); raw != "" {
		form.Days, err = strconv.Atoi(raw)
	}
	lifetime, valid := sharelinks.Lifetime(form.Days)
	switch {
	case err != nil || !valid:
		return form, 0, "Choose how long the link works: from 1 day to 1 year."
	case len([]rune(form.Label)) > sharelinks.MaxLabel:
		return form, 0, fmt.Sprintf("Keep the note to %d characters.", sharelinks.MaxLabel)
	}
	return form, lifetime, ""
}

// createAlbumLink mints a code and stores the link, returning it and the
// full code, which is shown once and never stored.
func (s *Server) createAlbumLink(r *http.Request, album *models.Album, form albumLinkForm, lifetime time.Duration) (*models.AlbumLink, string, error) {
	generated := sharelinks.Generate()
	created, err := s.store.CreateAlbumLink(r.Context(), album.ID, currentUser(r.Context()).ID, form.Label,
		generated.Prefix, generated.Hash, time.Now().Add(lifetime), form.AllowDownload)
	return created, generated.Full, err
}

// handleAlbumLinkRevoke stops a share link working.
func (s *Server) handleAlbumLinkRevoke(w http.ResponseWriter, r *http.Request) {
	album, ok := s.loadAdministerableAlbum(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.notFound(w, r, "No link by that name.")
		return
	}
	if err := s.store.RevokeAlbumLink(r.Context(), album.ID, id, time.Now()); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w, r, "No link by that name.")
			return
		}
		s.log.Error("album links: revoke", "album", album.ID, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The link couldn't be revoked. Please try again.")
		return
	}
	s.log.Info("album share link revoked", "actor", currentUser(r.Context()).ID, "album", album.ID, "link", id)
	s.renderAlbumLinks(w, r, album, http.StatusOK, "", "", albumLinkForm{})
}

// sharedFileView is one file on a share link's page.
type sharedFileView struct {
	Thumb, Preview, Original string
	Label                    string
	IsVideo                  bool
}

type sharedAlbumView struct {
	base
	Album      *models.Album
	Link       *models.AlbumLink
	Files      []sharedFileView
	Pagination paginationView
	// Code is the link's code, for the slideshow and download addresses.
	Code string
}

// shareGuestHeaders keeps a share link out of caches, search engines and the
// Referer header of anything the page links to.
func shareGuestHeaders(w http.ResponseWriter) {
	noStore(w)
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
}

// resolveShareLink finds the working link and album a request names, or
// answers with the same not-found page for every reason it does not work.
func (s *Server) resolveShareLink(w http.ResponseWriter, r *http.Request) (*models.AlbumLink, *models.Album, *http.Request, bool) {
	shareGuestHeaders(w)
	link, err := s.store.ResolveAlbumLink(r.Context(), r.PathValue("code"), time.Now())
	if err == nil {
		var album *models.Album
		album, err = s.store.AlbumByIDUncounted(r.Context(), link.AlbumID)
		if err == nil {
			return link, album, r.WithContext(context.WithValue(r.Context(), shareLinkKey, link)), true
		}
	}
	if !errors.Is(err, store.ErrNotFound) {
		s.log.Error("share link: resolve", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return nil, nil, r, false
	}
	s.notFound(w, r, "This link doesn't work any more. It may have expired or been withdrawn; ask whoever sent it for a new one.")
	return nil, nil, r, false
}

// sharedURL rewrites a file's own rendition URL to the share link's route.
func sharedURL(code, fileURL string) string {
	return "/s/" + code + fileURL
}

// handleSharedAlbum shows a share link's album to somebody without an account.
func (s *Server) handleSharedAlbum(w http.ResponseWriter, r *http.Request) {
	link, album, r, ok := s.resolveShareLink(w, r)
	if !ok {
		return
	}
	filter := store.FileQuery{AlbumID: &album.ID, SharedBy: &link.CreatedBy}
	total, err := s.store.CountFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("share link: count files", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	page, pager := pagination(r, total)
	filter.Limit, filter.Offset = defaultPageSize, (page-1)*defaultPageSize
	files, err := s.store.ListFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("share link: list files", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	code := r.PathValue("code")
	view := sharedAlbumView{base: s.base(r, album.Title), Album: album, Link: link, Pagination: pager, Code: code}
	for i, f := range files {
		label := f.Description
		if label == "" {
			kind := "Photo"
			if f.IsVideo() {
				kind = "Clip"
			}
			label = fmt.Sprintf("%s %d", kind, (page-1)*defaultPageSize+i+1)
		}
		view.Files = append(view.Files, sharedFileView{
			Thumb: sharedURL(code, f.ThumbURL()), Preview: sharedURL(code, f.PreviewURL()),
			Original: "/s/" + code + "/f/" + f.ID + "/raw", Label: label, IsVideo: f.IsVideo(),
		})
	}
	s.renderPage(w, r, http.StatusOK, "shared_album", view)
}

// sharedFile resolves the link and a file it may show.
func (s *Server) sharedFile(w http.ResponseWriter, r *http.Request) (*models.File, *http.Request, bool) {
	link, _, r, ok := s.resolveShareLink(w, r)
	if !ok {
		return nil, r, false
	}
	file, err := s.store.SharedAlbumFile(r.Context(), link, r.PathValue("id"))
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.log.Error("share link: file", "error", err)
		}
		s.notFound(w, r, "That file does not exist.")
		return nil, r, false
	}
	return file, r, true
}

func (s *Server) handleSharedThumb(w http.ResponseWriter, r *http.Request) {
	if file, r, ok := s.sharedFile(w, r); ok {
		s.serveFileThumb(w, r, file)
	}
}

func (s *Server) handleSharedPreview(w http.ResponseWriter, r *http.Request) {
	if file, r, ok := s.sharedFile(w, r); ok {
		s.serveFilePreview(w, r, file)
	}
}

func (s *Server) handleSharedRaw(w http.ResponseWriter, r *http.Request) {
	if file, r, ok := s.sharedFile(w, r); ok {
		s.serveFileRaw(w, r, file)
	}
}

// handleSharedSummary describes a share link's album as JSON, so another
// Comfyware app can show a card for a pasted link. It holds nothing the
// link's page does not show, and stops working with the link.
func (s *Server) handleSharedSummary(w http.ResponseWriter, r *http.Request) {
	link, album, r, ok := s.resolveShareLink(w, r)
	if !ok {
		return
	}
	filter := store.FileQuery{AlbumID: &album.ID, SharedBy: &link.CreatedBy}
	total, err := s.store.CountFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("share link: summary count", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	tiles, err := s.store.SharedAlbumTiles(r.Context(), link)
	if err != nil {
		s.log.Error("share link: summary tiles", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	code := r.PathValue("code")
	urls := make([]string, 0, len(tiles))
	for _, f := range tiles {
		urls = append(urls, s.absoluteURL(r, sharedURL(code, f.ThumbURL())))
	}
	cover := ui.NewCollage(urls, total, "")
	writeJSON(w, http.StatusOK, map[string]any{
		"title":       album.Title,
		"description": album.Description,
		"url":         s.absoluteURL(r, "/s/"+code),
		"file_count":  total,
		"tiles":       cover.Tiles,
		"more":        cover.More,
		"expires_at":  link.ExpiresAt.UTC().Format(time.RFC3339),
	})
}
