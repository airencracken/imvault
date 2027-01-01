// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/airencracken/comfylib/plaintext"
	"github.com/airencracken/comfylib/sharelink"

	"imvault/internal/models"
	"imvault/internal/store"
)

// newShareLinks connects comfylib's share links to Imvault's album_links
// table, the owner's switch in the settings table and the album rules.
func newShareLinks(st *store.Store) (*sharelink.Links, error) {
	return sharelink.New(sharelink.Config{
		Scheme:    store.AlbumLinkScheme,
		Store:     st.AlbumLinks(),
		Enabled:   st.ShareLinksEnabled,
		Available: st.AlbumLinkAvailable,
		Limits:    store.AlbumLinkLimits,
	})
}

// albumLinkRow is one share link as the album's administrators see it.
type albumLinkRow struct {
	Link sharelink.Link
	// Status is "working", "expired" or "revoked".
	Status string
	// Creator is the username of whoever made it, or empty for a removed
	// account.
	Creator  string
	Download bool
	// Join says what guests can do beyond looking, or is empty.
	Join string
}

type albumLinksView struct {
	base
	Album   *models.Album
	Rows    []albumLinkRow
	Working int
	// NewLink is the "copy this link now" panel for the link just made. It
	// is shown once.
	NewLink   template.HTML
	Error     string
	Label     string
	Lifetime  int
	Lifetimes []sharelink.Lifetime
	Max       int
	// Disabled says an administrator has turned share links off.
	Disabled bool
	// AllowDownload keeps the box ticked when a form comes back with an
	// error.
	AllowDownload bool
	// Join asks whether guests can join, or is empty when neither way is
	// open to this account.
	Join template.HTML
}

// albumLinkForm is what the owner typed into the share link form, kept so a
// form that comes back with an error still holds it.
type albumLinkForm struct {
	Label         string
	Lifetime      sharelink.Lifetime
	AllowDownload bool
	// Join is the join choice as an include value, or empty.
	Join string
}

// albumLinkHistory caps how many links, working or not, an album page lists.
const albumLinkHistory = 50

func albumLinkRows(links []sharelink.Link, creators map[int64]string, now time.Time) ([]albumLinkRow, int) {
	rows := make([]albumLinkRow, 0, len(links))
	working := 0
	for _, link := range links {
		status := link.Status(now)
		if status == sharelink.Working {
			working++
		}
		rows = append(rows, albumLinkRow{Link: link, Status: string(status), Creator: creators[link.Member],
			Download: store.AlbumLinkAllowsDownload(link), Join: link.JoinLabel()})
	}
	return rows, working
}

// albumLinks builds the share link panel of an album.
func (s *Server) albumLinks(r *http.Request, album *models.Album) (*albumLinksView, error) {
	links, err := s.shareLinks.History(r.Context(), sharelink.Actor{Owner: true},
		sharelink.Filter{Item: store.AlbumLinkItem(album.ID), Limit: albumLinkHistory})
	if err != nil {
		return nil, err
	}
	extra, err := s.store.AlbumLinkContextFor(r.Context(), links)
	if err != nil {
		return nil, err
	}
	enabled, err := s.shareLinks.Enabled(r.Context())
	if err != nil {
		return nil, err
	}
	rows, working := albumLinkRows(links, extra.Creators, time.Now())
	return &albumLinksView{
		base: s.base(r, album.Title+" share links"), Album: album, Rows: rows, Working: working,
		Lifetime: sharelink.DefaultLifetimeDays, Lifetimes: sharelink.Lifetimes(), Max: store.MaxWorkingAlbumLinks,
		Disabled: !enabled, Join: s.joinChoice(r.Context(), currentUser(r.Context()), "").HTML(),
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
	if newURL != "" {
		view.NewLink = sharelink.CopyPanel(newURL)
	}
	view.Error = problem
	if problem != "" {
		view.Label, view.AllowDownload = form.Label, form.AllowDownload
		view.Join = s.joinChoice(r.Context(), currentUser(r.Context()), form.Join).HTML()
		if form.Lifetime.Days != 0 {
			view.Lifetime = form.Lifetime.Days
		}
	}
	if isHTMX(r) {
		s.renderPartialStatus(w, r, status, "album_links_panel", view)
		return
	}
	s.renderPage(w, r, status, "album_links", view)
}

// albumLinkRefusal turns a refused create into a status and a sentence.
func albumLinkRefusal(err error, folkweave bool) (int, string, bool) {
	switch {
	case errors.Is(err, sharelink.ErrItemLimit), errors.Is(err, sharelink.ErrMemberLimit):
		where := "Revoke one to make another."
		if folkweave {
			where = "Revoke one under Share by link to share it to Folkweave."
		}
		return http.StatusConflict, fmt.Sprintf("This album already has %d working links. %s", store.MaxWorkingAlbumLinks, where), true
	case errors.Is(err, sharelink.ErrDisabled):
		return http.StatusConflict, "An administrator has turned off sharing albums by link on this Imvault.", true
	case errors.Is(err, store.ErrLinkPlacesOff):
		return http.StatusConflict, "An administrator has not turned on links that let people join straight away.", true
	case errors.Is(err, store.ErrLinkInviter):
		return http.StatusForbidden, "You do not have permission to invite people, so your link cannot let them join.", true
	case errors.Is(err, store.ErrLinkInviteTerms):
		return http.StatusUnprocessableEntity, "A link that lets people join straight away can last up to 1 month.", true
	}
	return 0, "", false
}

// handleAlbumLinkCreate makes a share link for an album its owner or an
// administrator controls.
func (s *Server) handleAlbumLinkCreate(w http.ResponseWriter, r *http.Request) {
	album, ok := s.loadAdministerableAlbum(w, r)
	if !ok {
		return
	}
	form, problem := readAlbumLinkForm(r)
	if problem != "" {
		s.renderAlbumLinks(w, r, album, http.StatusUnprocessableEntity, "", problem, form)
		return
	}
	created, err := s.createAlbumLink(r, album, form)
	if status, message, refused := albumLinkRefusal(err, false); refused {
		s.renderAlbumLinks(w, r, album, status, "", message, form)
		return
	}
	if err != nil {
		s.log.Error("album links: create", "album", album.ID, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The link couldn't be made. Please try again.")
		return
	}
	s.log.Info("album share link created", "actor", created.Link.Member, "album", album.ID, "link", created.Link.ID,
		"prefix", created.Link.Prefix, "download", form.AllowDownload, "join", form.Join)
	s.renderAlbumLinks(w, r, album, http.StatusOK, s.absoluteURL(r, "/s/"+created.Token), "", albumLinkForm{})
}

// readAlbumLinkForm reads and checks the share link form, returning what it
// asks for or what is wrong with it.
//
// The lifetime field is "lifetime". Imvault 0.32.0 called it "days", so a
// form left open across the upgrade posts that instead; it is still read,
// for one release, so such a link keeps the lifetime its owner chose.
func readAlbumLinkForm(r *http.Request) (albumLinkForm, string) {
	form := albumLinkForm{AllowDownload: r.FormValue("allow_download") != ""}
	raw := r.FormValue(sharelink.FieldLifetime)
	if _, sent := r.Form[sharelink.FieldLifetime]; !sent {
		raw = r.FormValue("days")
	}
	lifetime, lifetimeErr := sharelink.ParseLifetime(raw)
	form.Lifetime = lifetime
	label := strings.TrimSpace(r.FormValue("label"))
	form.Label = label
	choice, joinErr := sharelink.ParseJoin(r.Form)
	form.Join = choice
	switch {
	case joinErr != nil:
		return form, fmt.Sprintf("Choose how many people can join straight away: 1 to %d.", sharelink.MaxPlaces)
	case lifetimeErr != nil:
		return form, "Choose how long the link works: 1 day, 1 week, 1 month, 3 months or 1 year."
	case !utf8.ValidString(label):
		return form, "The note contains characters that cannot be read."
	}
	// One line, without control characters or direction overrides that
	// would garble the list it is shown in.
	form.Label = plaintext.Line(label, len(label)+1)
	if utf8.RuneCountInString(form.Label) > store.MaxAlbumLinkLabel {
		return form, fmt.Sprintf("Keep the note to %d characters.", store.MaxAlbumLinkLabel)
	}
	return form, ""
}

// createAlbumLink makes the link as the current member. The token is shown
// once and never stored.
func (s *Server) createAlbumLink(r *http.Request, album *models.Album, form albumLinkForm) (sharelink.Created, error) {
	var include []string
	if form.AllowDownload {
		include = append(include, store.AlbumLinkDownload)
	}
	if form.Join != "" {
		include = append(include, form.Join)
	}
	return s.shareLinks.Create(r.Context(), sharelink.Request{
		Member: currentUser(r.Context()).ID, Item: store.AlbumLinkItem(album.ID),
		Lifetime: form.Lifetime, Note: form.Label, Include: include,
	})
}

// handleAlbumLinkRevoke stops a share link working. Whoever administers the
// album may revoke any of its links, but only its own.
func (s *Server) handleAlbumLinkRevoke(w http.ResponseWriter, r *http.Request) {
	album, ok := s.loadAdministerableAlbum(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = s.shareLinks.RevokeOnItem(r.Context(), store.AlbumLinkItem(album.ID), id)
	}
	if err != nil {
		if errors.Is(err, sharelink.ErrNotFound) || errors.Is(err, strconv.ErrSyntax) || errors.Is(err, strconv.ErrRange) {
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
