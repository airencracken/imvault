// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"time"

	"github.com/airencracken/comfylib/displaytime"
	"github.com/airencracken/comfylib/sharelink"

	"imvault/internal/store"
)

// memberShareLinkHistory caps how many links a member's own page lists. The
// revoke-all control counts every working link, not only the listed ones.
const memberShareLinkHistory = 200

type memberShareLinksView struct {
	base
	Body template.HTML
}

// handleMemberShareLinks lists the signed-in member's own album share links
// across every album, newest first, with "Revoke all my links" above them.
// Whose links come only from the session; an administrator sees their own
// here and everyone's on the admin page.
func (s *Server) handleMemberShareLinks(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	ctx := r.Context()
	user := currentUser(ctx)
	actor := sharelink.Actor{Member: user.ID}
	fail := func(step string, err error) {
		s.log.Error("member share links: "+step, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
	}
	enabled, err := s.shareLinks.Enabled(ctx)
	if err != nil {
		fail("setting", err)
		return
	}
	links, err := s.shareLinks.History(ctx, actor, sharelink.Filter{Limit: memberShareLinkHistory})
	if err != nil {
		fail("list", err)
		return
	}
	working, err := s.shareLinks.WorkingMine(ctx, actor)
	if err != nil {
		fail("count", err)
		return
	}
	extra, err := s.store.AlbumLinkContextFor(ctx, links)
	if err != nil {
		fail("context", err)
		return
	}
	rows := make([]sharelink.Row, 0, len(links))
	for _, link := range links {
		row := sharelink.Row{Link: link, Title: "A removed album", RevokeURL: fmt.Sprintf("/share-links/%d/revoke", link.ID)}
		if albumID, ok := store.AlbumLinkAlbum(link.Item); ok {
			if album := extra.Albums[albumID]; album != nil && canAdministerAlbum(user, album) {
				row.Title, row.ItemURL = album.Title, "/a/"+album.Slug+"#share-links"
			}
		}
		rows = append(rows, row)
	}
	view := memberShareLinksView{base: s.base(r, "Your share links")}
	csrf := csrfToken(ctx)
	view.Body = sharelink.MemberLinks{
		Enabled: enabled,
		Disabled: "An administrator has turned off sharing albums by link on this Imvault, so none of your links " +
			"work right now. You can still revoke them.",
		RevokeAll: sharelink.RevokeAll{Action: "/share-links/revoke-all", CSRFField: "csrf_token", CSRF: csrf,
			Working: working, Notice: view.Notice, Error: view.Error},
		List: sharelink.List{Rows: rows, CSRFField: "csrf_token", CSRF: csrf, Now: time.Now(),
			Times: displaytime.New(preferredTimezone(r)), Empty: "You have not shared an album by link yet."},
	}.HTML()
	s.renderPage(w, r, http.StatusOK, "share_links", view)
}

// handleMemberShareLinksRevokeAll stops every working link the signed-in
// member made, once they have ticked the confirmation box. It works while
// sharing is off, and the form cannot name another member.
func (s *Server) handleMemberShareLinksRevokeAll(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form could not be read.")
		return
	}
	if err := sharelink.ParseRevokeAll(r.PostForm); err != nil {
		s.redirectFlash(w, r, "/share-links", flashError, err.Error())
		return
	}
	user := currentUser(r.Context())
	n, err := s.shareLinks.RevokeAllMine(r.Context(), sharelink.Actor{Member: user.ID})
	if err != nil {
		s.log.Error("member share links: revoke all", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Your links couldn't be revoked. Please try again.")
		return
	}
	s.log.Info("album share links revoked", "actor", user.ID, "count", n)
	s.redirectFlash(w, r, "/share-links", flashNotice, sharelink.RevokedNotice(n))
}

// handleMemberShareLinkRevoke stops one of the signed-in member's own links.
// Another member's link answers as an unknown one.
func (s *Server) handleMemberShareLinkRevoke(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = s.shareLinks.Revoke(r.Context(), sharelink.Actor{Member: user.ID}, id)
	}
	if err != nil {
		var numErr *strconv.NumError
		if errors.Is(err, sharelink.ErrNotFound) || errors.As(err, &numErr) {
			s.notFound(w, r, "No link by that name.")
			return
		}
		s.log.Error("member share links: revoke", "link", id, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The link couldn't be revoked. Please try again.")
		return
	}
	s.log.Info("album share link revoked", "actor", user.ID, "link", id)
	s.redirectFlash(w, r, "/share-links", flashNotice, "Link revoked. Anyone holding it can no longer see the album.")
}
