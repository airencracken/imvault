// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/airencracken/comfylib/suite"

	"imvault/internal/sharelinks"
	"imvault/internal/store"
)

// folkweaveLinkLabel names the share links made for Folkweave in the owner's
// list, so they can tell them apart from links they sent themselves.
const folkweaveLinkLabel = "Shared to Folkweave"

// folkweaveAddress finds Folkweave in the Apps setting. The setting is
// checked when the templates are built, so a value that does not parse has
// already stopped the server; here it only means there is nothing to share
// to.
func folkweaveAddress(apps string) string {
	parsed, err := suite.ParseApps(apps)
	if err != nil {
		return ""
	}
	for _, app := range parsed {
		if app.ID == "folkweave" {
			return app.URL
		}
	}
	return ""
}

// folkweaveShareURL is where Folkweave's composer opens with a link and some
// text filled in. Folkweave may live under a path, so the share page is added
// to it rather than to the origin.
func folkweaveShareURL(base, link, text string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/share"
	u.RawPath = ""
	u.RawQuery = url.Values{"url": {link}, "text": {text}}.Encode()
	u.Fragment = ""
	return u.String(), nil
}

// folkweaveShareView is the small form on the album page.
type folkweaveShareView struct {
	Days    int
	Choices []int
}

// folkweaveShare offers the form when the suite has a Folkweave and the
// viewer may make links for the album.
func (s *Server) folkweaveShare(view *albumView) *folkweaveShareView {
	if s.folkweaveURL == "" || view.Links == nil {
		return nil
	}
	return &folkweaveShareView{Days: view.Links.Days, Choices: view.Links.Choices}
}

// handleAlbumFolkweave makes a share link for the album and opens Folkweave's
// composer with it, so the owner can post the album to the people there. The
// link is an ordinary one: it is listed with the others, expires on time and
// can be revoked, and it never allows the zip download.
func (s *Server) handleAlbumFolkweave(w http.ResponseWriter, r *http.Request) {
	if s.folkweaveURL == "" {
		s.notFound(w, r, "This Imvault is not connected to a Folkweave.")
		return
	}
	album, ok := s.loadAdministerableAlbum(w, r)
	if !ok {
		return
	}
	back := "/a/" + album.Slug
	form, lifetime, problem := readAlbumLinkForm(r)
	if problem != "" {
		s.redirectFlash(w, r, back, flashError, problem)
		return
	}
	form.Label, form.AllowDownload = folkweaveLinkLabel, false
	created, full, err := s.createAlbumLink(r, album, form, lifetime)
	if errors.Is(err, store.ErrTooManyLinks) {
		s.redirectFlash(w, r, back, flashError,
			fmt.Sprintf("This album already has %d working links. Revoke one under Share by link to share it to Folkweave.", sharelinks.MaxActivePerAlbum))
		return
	}
	if err != nil {
		s.log.Error("folkweave share: create link", "album", album.ID, "error", err)
		s.redirectFlash(w, r, back, flashError, "The link couldn't be made. Please try again.")
		return
	}
	target, err := folkweaveShareURL(s.folkweaveURL, s.absoluteURL(r, "/s/"+full), album.Title)
	if err != nil {
		s.log.Error("folkweave share: address", "error", err)
		s.redirectFlash(w, r, back, flashError, "Folkweave's address could not be used. Ask your administrator to check the Apps setting.")
		return
	}
	s.log.Info("album shared to folkweave", "actor", created.CreatedBy, "album", album.ID, "link", created.ID, "prefix", created.Prefix)
	noStore(w)
	// The address holds a working link, so it must not leak in a Referer
	// from Folkweave's page onwards either.
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, target, http.StatusSeeOther)
}
