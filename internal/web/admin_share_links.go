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

// adminShareLinkHistory caps how many links the owner's page lists.
const adminShareLinkHistory = 200

type adminShareLinksView struct {
	base
	Enabled bool
	Switch  template.HTML
	Joining template.HTML
	List    template.HTML
	Working int
}

// handleAdminShareLinks shows the owner's switch for album share links and
// every member's links, newest first, with a revoke button on each working
// one.
func (s *Server) handleAdminShareLinks(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	ctx := r.Context()
	enabled, err := s.shareLinks.Enabled(ctx)
	if err != nil {
		s.log.Error("admin share links: setting", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	places, err := s.store.LinkPlacesEnabled(ctx)
	if err != nil {
		s.log.Error("admin share links: joining setting", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	links, err := s.shareLinks.History(ctx, sharelink.Actor{Member: currentUser(ctx).ID, Owner: true}, sharelink.Filter{Limit: adminShareLinkHistory})
	if err != nil {
		s.log.Error("admin share links: list", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	extra, err := s.store.AlbumLinkContextFor(ctx, links)
	if err != nil {
		s.log.Error("admin share links: context", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	now := time.Now()
	view := adminShareLinksView{base: s.base(r, "Share links"), Enabled: enabled}
	rows := make([]sharelink.Row, 0, len(links))
	for _, link := range links {
		row := sharelink.Row{Link: link, Title: "A removed album", Member: extra.Creators[link.Member],
			RevokeURL: fmt.Sprintf("/admin/share-links/%d/revoke", link.ID)}
		if row.Member == "" {
			row.Member = "a former account"
		}
		if albumID, ok := store.AlbumLinkAlbum(link.Item); ok {
			if album := extra.Albums[albumID]; album != nil {
				row.Title, row.ItemURL = album.Title, "/a/"+album.Slug+"#share-links"
			}
		}
		if link.Active(now) {
			view.Working++
		}
		rows = append(rows, row)
	}
	csrf := csrfToken(ctx)
	view.Switch = sharelink.Switch{Action: "/admin/share-links", CSRFField: "csrf_token", CSRF: csrf, Enabled: enabled}.HTML()
	view.Joining = sharelink.Switch{Action: "/admin/share-links/joining", CSRFField: "csrf_token", CSRF: csrf, Enabled: places, Joining: true}.HTML()
	view.List = sharelink.List{Rows: rows, CSRFField: "csrf_token", CSRF: csrf, Now: now,
		Times: displaytime.New(preferredTimezone(r)), Empty: "Nobody has made a share link yet."}.HTML()
	s.renderPage(w, r, http.StatusOK, "admin_share_links", view)
}

// handleAdminShareLinksSwitch turns album share links on or off for the
// whole instance. Off stops every existing link until they are turned on
// again; links still expire on their own dates meanwhile.
func (s *Server) handleAdminShareLinksSwitch(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form could not be read.")
		return
	}
	enabled := sharelink.ParseSwitch(r.PostForm)
	if err := s.store.SetShareLinksEnabled(r.Context(), enabled); err != nil {
		s.log.Error("admin share links: save setting", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The setting couldn't be saved. Please try again.")
		return
	}
	s.log.Info("share links switched", "actor", currentUser(r.Context()).ID, "enabled", enabled)
	message := "Share links are on. Links that have not expired or been revoked work again."
	if !enabled {
		message = "Share links are off. No link works, and none can be made, until you turn them back on."
	}
	s.redirectFlash(w, r, "/admin/share-links", flashNotice, message)
}

// handleAdminLinkPlaces lets share links admit people without approval, or
// stops them, including links already made. The links go on showing albums.
func (s *Server) handleAdminLinkPlaces(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form could not be read.")
		return
	}
	enabled := sharelink.ParseSwitch(r.PostForm)
	if err := s.store.SetLinkPlaces(r.Context(), enabled); err != nil {
		s.log.Error("admin share links: save joining setting", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The setting couldn't be saved. Please try again.")
		return
	}
	s.log.Info("joining by share link switched", "actor", currentUser(r.Context()).ID, "enabled", enabled)
	message := "Members who can invite people can now make links that let people join straight away."
	if !enabled {
		message = "Share links no longer let anybody join straight away. They still show their albums."
	}
	s.redirectFlash(w, r, "/admin/share-links", flashNotice, message)
}

// handleAdminShareLinkRevoke stops any member's link working.
func (s *Server) handleAdminShareLinkRevoke(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = s.shareLinks.Revoke(r.Context(), sharelink.Actor{Member: user.ID, Owner: true}, id)
	}
	if err != nil {
		var numErr *strconv.NumError
		if errors.Is(err, sharelink.ErrNotFound) || errors.As(err, &numErr) {
			s.notFound(w, r, "No link by that name.")
			return
		}
		s.log.Error("admin share links: revoke", "link", id, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The link couldn't be revoked. Please try again.")
		return
	}
	s.log.Info("album share link revoked", "actor", user.ID, "link", id, "owner", true)
	s.redirectFlash(w, r, "/admin/share-links", flashNotice, "Link revoked. Anyone holding it can no longer see the album.")
}
