// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/airencracken/comfylib/csp"
	"github.com/airencracken/comfylib/sharelink"
	"github.com/airencracken/comfylib/ui"

	"imvault/internal/models"
	"imvault/internal/store"
)

// guestLink is a working share link as the guest routes use it.
type guestLink struct {
	sharelink.Link
	AlbumID       int64
	AllowDownload bool
	// Code is the presented token, for the addresses the page links to.
	Code string
}

var (
	shareLinkKey  = ctxKey{"shareLink"}
	guestRouteKey = ctxKey{"guestRoute"}
)

// viaShareLink reports whether the request is a share link guest's.
func viaShareLink(ctx context.Context) bool {
	link, ok := ctx.Value(shareLinkKey).(*guestLink)
	return ok && link != nil
}

// onGuestRoute reports whether the request came in on a share link route,
// working or not, so its error pages use the guest layout.
func onGuestRoute(ctx context.Context) bool {
	on, _ := ctx.Value(guestRouteKey).(bool)
	return on
}

// The guest policies start from comfylib's strict share link policy. The
// album page needs nothing more: its own stylesheets and thumbnails. Files
// may be clips, which the browser plays as media.
var (
	guestPolicy = mustSharePolicy(sharelink.Allowance{Directive: "media-src", Sources: []string{"'self'"}})
	// guestSlideshowPolicy adds what the slideshow's own script needs: the
	// script itself, fetching the next slide's page, and the interval form.
	// Nothing outside this origin, and still no inline script.
	guestSlideshowPolicy = guestPolicy.MustWith("script-src", "'self'").
				MustWith("connect-src", "'self'").MustWith("form-action", "'self'")
	// guestViewerPolicy lets the full-screen viewer run its own script and
	// fetch further pages of the same album.
	guestViewerPolicy = guestPolicy.MustWith("script-src", "'self'").MustWith("connect-src", "'self'")
)

func mustSharePolicy(allow ...sharelink.Allowance) csp.Policy {
	policy, err := sharelink.Policy(allow)
	if err != nil {
		panic(err)
	}
	return policy
}

// sharePage is how the neutral "no longer available" page looks: Imvault's
// stylesheets and palette, and nothing else of the site.
func (s *Server) sharePage() sharelink.Page {
	palette, err := ui.ParsePalette(s.branding().Palette)
	if err != nil {
		palette = ""
	}
	return sharelink.Page{
		Stylesheets: []string{"/static/css/app.css", "/static/comfyware/palettes.css", "/static/comfyware/components.css"},
		Palette:     palette,
	}
}

// resolveShareLink finds the working link and album a request names, or
// answers with comfylib's neutral page for every reason it does not work.
func (s *Server) resolveShareLink(w http.ResponseWriter, r *http.Request) (*guestLink, *models.Album, *http.Request, bool) {
	r = r.WithContext(context.WithValue(r.Context(), guestRouteKey, true))
	sharelink.SetHeaders(w.Header(), guestPolicy)
	code := r.PathValue("code")
	link, err := s.shareLinks.Resolve(r.Context(), code)
	var album *models.Album
	if err == nil {
		albumID, _ := store.AlbumLinkAlbum(link.Item)
		album, err = s.store.AlbumByIDUncounted(r.Context(), albumID)
		if errors.Is(err, store.ErrNotFound) {
			err = sharelink.ErrUnavailable
		}
	}
	switch {
	case errors.Is(err, sharelink.ErrUnavailable):
		sharelink.WriteUnavailable(w, r, s.sharePage())
		return nil, nil, r, false
	case err != nil:
		s.log.Error("share link: resolve", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return nil, nil, r, false
	}
	guest := &guestLink{Link: link, AlbumID: album.ID, AllowDownload: store.AlbumLinkAllowsDownload(link), Code: code}
	return guest, album, r.WithContext(context.WithValue(r.Context(), shareLinkKey, guest)), true
}

// renderGuestPage writes a page in the guest layout under a share link
// policy. A HEAD request gets the headers alone.
func (s *Server) renderGuestPage(w http.ResponseWriter, r *http.Request, status int, policy csp.Policy, name string, data any) {
	var buf bytes.Buffer
	if err := s.render.guestPage(&buf, name, data); err != nil {
		s.log.Error("render guest page", "template", name, "error", err)
		sharelink.SetHeaders(w.Header(), guestPolicy)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	sharelink.SetHeaders(w.Header(), policy)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		s.writeBody(w, buf.Bytes())
	}
}

// sharedURL rewrites a file's own rendition URL to the share link's route,
// as an absolute path for the summary that other apps read.
func sharedURL(code, fileURL string) string {
	return "/s/" + code + fileURL
}

// guestURL is a file's rendition URL relative to the link's album page,
// /s/<code>/, and its slideshow, so the guest pages never repeat the token:
// the browser resolves the address against the page it is on.
func guestURL(fileURL string) string {
	return strings.TrimPrefix(fileURL, "/")
}

// handleSharedAlbumAddress sends the address a link is handed out as,
// /s/<code>, to its album page at /s/<code>/, whose addresses are relative.
// A link that does not work gets the neutral page here as well.
func (s *Server) handleSharedAlbumAddress(w http.ResponseWriter, r *http.Request) {
	link, album, r, ok := s.resolveShareLink(w, r)
	if !ok {
		return
	}
	if sharelink.WantsText(r) {
		s.sharedAlbumText(w, r, link, album)
		return
	}
	w.Header().Add("Vary", "Accept")
	target := "/s/" + url.PathEscape(link.Code) + "/"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusPermanentRedirect)
}

// sharedFileView is one file on a share link's page.
type sharedFileView struct {
	Thumb, Preview, Original string
	Label                    string
	IsVideo                  bool
	Item                     viewerItem
}

type sharedAlbumView struct {
	base
	Album      *models.Album
	Link       *guestLink
	Files      []sharedFileView
	Pagination paginationView
	// Viewer is set on the page that carries the full-screen viewer, and Open
	// is the file it was asked to open there.
	Viewer bool
	Open   *sharedFileView
	// Join is the line offering a way to join, or nil.
	Join *sharelink.JoinLine
}

// sharedFiles is what a link shows of its album: the creator's own files and
// anything public anyway.
func sharedFiles(link *guestLink) store.FileQuery {
	return store.FileQuery{AlbumID: &link.AlbumID, SharedBy: &link.Member}
}

// handleSharedAlbum shows a share link's album to somebody without an account.
func (s *Server) handleSharedAlbum(w http.ResponseWriter, r *http.Request) {
	s.showSharedAlbum(w, r, false)
}

func (s *Server) showSharedAlbum(w http.ResponseWriter, r *http.Request, viewer bool) {
	link, album, r, ok := s.resolveShareLink(w, r)
	if !ok {
		return
	}
	if sharelink.WantsText(r) {
		s.sharedAlbumText(w, r, link, album)
		return
	}
	w.Header().Add("Vary", "Accept")
	r, open := withoutOpen(r)
	filter := sharedFiles(link)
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
	view := sharedAlbumView{base: s.base(r, album.Title), Album: album, Link: link, Pagination: pager, Viewer: viewer}
	for i, f := range files {
		view.Files = append(view.Files, newSharedFileView(f, pager.First()+i))
	}
	if view.Join, err = s.shareJoinLine(r.Context(), link); err != nil {
		s.log.Error("share link: read whether guests can join", "error", err)
	}
	policy := guestPolicy
	if viewer {
		policy = guestViewerPolicy
		for i := range view.Files {
			if view.Files[i].Item.ID == open {
				view.Open = &view.Files[i]
			}
		}
	}
	s.renderGuestPage(w, r, http.StatusOK, policy, "shared_album", view)
}

// newSharedFileView describes a file by its description, or else by its place
// in the album: its name is the uploader's and stays with them.
func newSharedFileView(f *models.File, position int) sharedFileView {
	label := f.Description
	if label == "" {
		kind := "Photo"
		if f.IsVideo() {
			kind = "Clip"
		}
		label = fmt.Sprintf("%s %d", kind, position)
	}
	return sharedFileView{
		Thumb: guestURL(f.ThumbURL()), Preview: guestURL(f.PreviewURL()),
		Original: "f/" + f.ID + "/raw", Label: label, IsVideo: f.IsVideo(),
		Item: newGuestViewerItem(f, label),
	}
}

// sharedFile resolves the link and a file it may show.
func (s *Server) sharedFile(w http.ResponseWriter, r *http.Request) (*models.File, *http.Request, bool) {
	link, _, r, ok := s.resolveShareLink(w, r)
	if !ok {
		return nil, r, false
	}
	file, err := s.store.SharedAlbumFile(r.Context(), link.AlbumID, link.Member, r.PathValue("id"))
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
	total, err := s.store.CountFiles(r.Context(), sharedFiles(link))
	if err != nil {
		s.log.Error("share link: summary count", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	tiles, err := s.store.SharedAlbumTiles(r.Context(), link.AlbumID, link.Member)
	if err != nil {
		s.log.Error("share link: summary tiles", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	urls := make([]string, 0, len(tiles))
	for _, f := range tiles {
		urls = append(urls, s.absoluteURL(r, sharedURL(link.Code, f.ThumbURL())))
	}
	cover := ui.NewCollage(urls, total, "")
	writeJSON(w, http.StatusOK, map[string]any{
		"title":       album.Title,
		"description": album.Description,
		"url":         s.absoluteURL(r, "/s/"+link.Code),
		"file_count":  total,
		"tiles":       cover.Tiles,
		"more":        cover.More,
		"expires_at":  link.Expires.UTC().Format(time.RFC3339),
	})
}

// sharedAlbumText uses the same visibility filter as the gallery. A preview
// needs neither file identifiers nor the guest code embedded in tile URLs.
func (s *Server) sharedAlbumText(w http.ResponseWriter, r *http.Request, link *guestLink, album *models.Album) {
	count, err := s.store.CountFiles(r.Context(), sharedFiles(link))
	if err != nil {
		s.log.Error("share link: count files", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load the album. Please try again.")
		return
	}
	label := fmt.Sprintf("%d files", count)
	if count == 1 {
		label = "1 file"
	}
	card := sharelink.Card{Title: album.Title, Source: label, Summary: album.Description, Sharer: album.Username, Expires: link.Expires}
	if err := sharelink.WriteCard(w, r, sharelink.Page{}, card); err != nil {
		s.log.Error("share link: text preview", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not show the album. Please try again.")
	}
}
