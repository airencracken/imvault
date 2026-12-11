// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/comfylib/sharelink"
	"github.com/airencracken/comfylib/sharelink/sharelinktest"

	"imvault/internal/models"
	"imvault/internal/store"
)

// mint makes a link straight through comfylib, as the member, and returns
// its token.
func (f shareFixture) mint(t *testing.T, albumID, member int64) string {
	t.Helper()
	created, err := f.h.srv.shareLinks.Create(t.Context(), sharelink.Request{Member: member, Item: store.AlbumLinkItem(albumID),
		Lifetime: sharelink.DefaultLifetime(), Note: "private note for Grandma"})
	if err != nil {
		t.Fatal(err)
	}
	return created.Token
}

// publicFixture is a share fixture whose files carry the private details a
// guest must never see: a contributor's members-only and private files, and
// the camera and location of the owner's own private photo.
func publicFixture(t *testing.T) (shareFixture, []string) {
	t.Helper()
	f := newShareFixture(t)
	if _, err := f.h.store.DB().ExecContext(t.Context(), `UPDATE blobs SET details_json = ?
		WHERE sha256 = (SELECT sha256 FROM files WHERE id = ?)`,
		`{"camera":"Zorki Forbidden 4K","latitude":51.50741,"longitude":-0.12761,"serial":"SN-0042-SECRET"}`, f.ids["owner-private"]); err != nil {
		t.Fatal(err)
	}
	forbidden := []string{
		// Other members, and what they did not share.
		"share-contributor", "guest-private.jpg", "guest-members.jpg", f.ids["guest-private"], f.ids["guest-members"],
		// Original file names, camera details and location of shared files.
		"owner-private.jpg", "Zorki Forbidden 4K", "SN-0042-SECRET", "51.50741", "-0.12761", gpsMarker, "GPSLongitude",
		// The link's private note and anything of a member's page. (The CSRF
		// cookie every visitor is issued holds nothing private.)
		"private note for Grandma", "csrf-token", `name="csrf_token"`, "Sign out",
	}
	return f, forbidden
}

// The real share link routes keep comfylib's public route contract: a
// working link answers 200 with the public headers and no script, and every
// way a link can fail, Imvault's own and malformed tokens alike, answers the
// same neutral 404 page byte for byte. No response holds a private string.
func TestShareLinkPublicContract(t *testing.T) {
	for _, route := range []struct {
		name string
		path func(f shareFixture) func(string) string
	}{
		{"album page", func(shareFixture) func(string) string { return func(tok string) string { return "/s/" + tok + "/" } }},
		{"thumbnail", func(f shareFixture) func(string) string {
			return func(tok string) string { return "/s/" + tok + "/f/" + f.ids["owner-private"] + "/thumb" }
		}},
	} {
		t.Run(route.name, func(t *testing.T) {
			f, forbidden := publicFixture(t)
			admin := f.h.provisionAdmin("public-admin")
			f.h.provisionAdmin("public-admin-two")
			sharelinktest.CheckPublic(t, sharelinktest.PublicSetup{
				Handler: f.h.srv.Handler(),
				Path:    route.path(f),
				Scheme:  store.AlbumLinkScheme,
				Working: func(t *testing.T) string { return f.mint(t, f.album.ID, f.owner.ID) },
				Failures: []sharelinktest.Failure{
					{Name: "expired by one second", Arrange: func(t *testing.T) string {
						tok := f.mint(t, f.album.ID, f.owner.ID)
						key, _ := store.AlbumLinkScheme.Parse(tok)
						if _, err := f.h.store.DB().ExecContext(t.Context(), `UPDATE album_links SET created_at = created_at - 100, expires_at = ? WHERE prefix = ?`,
							time.Now().Unix()-1, key.Prefix); err != nil {
							t.Fatal(err)
						}
						return tok
					}},
					{Name: "revoked", Arrange: func(t *testing.T) string {
						tok := f.mint(t, f.album.ID, f.owner.ID)
						link, err := f.h.srv.shareLinks.Resolve(t.Context(), tok)
						if err != nil {
							t.Fatal(err)
						}
						if err := f.h.srv.shareLinks.Revoke(t.Context(), sharelink.Actor{Member: f.owner.ID}, link.ID); err != nil {
							t.Fatal(err)
						}
						return tok
					}},
					{Name: "album deleted", Arrange: func(t *testing.T) string {
						album, err := f.h.store.CreateAlbum(t.Context(), f.owner.ID, store.AlbumInput{Title: "Gone", Visibility: models.VisibilityMembers})
						if err != nil {
							t.Fatal(err)
						}
						tok := f.mint(t, album.ID, f.owner.ID)
						if err := f.h.store.DeleteAlbum(t.Context(), album.ID); err != nil {
							t.Fatal(err)
						}
						return tok
					}},
					{Name: "creator disabled", Arrange: func(t *testing.T) string {
						tok := f.mint(t, f.album.ID, admin.ID)
						if _, err := f.h.store.DB().ExecContext(t.Context(), `UPDATE users SET disabled = 1 WHERE id = ?`, admin.ID); err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() {
							if _, err := f.h.store.DB().ExecContext(context.Background(), `UPDATE users SET disabled = 0 WHERE id = ?`, admin.ID); err != nil {
								t.Error(err)
							}
						})
						return tok
					}},
					{Name: "creator suspended", Arrange: func(t *testing.T) string {
						album, err := f.h.store.CreateAlbum(t.Context(), f.contributor.ID, store.AlbumInput{Title: "Contributor's", Visibility: models.VisibilityMembers})
						if err != nil {
							t.Fatal(err)
						}
						tok := f.mint(t, album.ID, f.contributor.ID)
						if err := f.h.store.SetUserDisabled(t.Context(), f.contributor.ID, true); err != nil {
							t.Fatal(err)
						}
						return tok
					}},
					{Name: "creator no longer administers the album", Arrange: func(t *testing.T) string {
						demoted := f.h.provisionAdmin(fmt.Sprintf("demoted-%d", time.Now().UnixNano()))
						tok := f.mint(t, f.album.ID, demoted.ID)
						if err := f.h.store.SetUserRole(t.Context(), demoted.ID, models.RoleMember); err != nil {
							t.Fatal(err)
						}
						return tok
					}},
					{Name: "sharing turned off", Arrange: func(t *testing.T) string {
						tok := f.mint(t, f.album.ID, f.owner.ID)
						if err := f.h.store.SetShareLinksEnabled(t.Context(), false); err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() {
							if err := f.h.store.SetShareLinksEnabled(context.Background(), true); err != nil {
								t.Error(err)
							}
						})
						return tok
					}},
				},
				Forbidden: forbidden,
			})
		})
	}
}

// The guest slideshow keeps its script, under a policy that allows this
// origin's script and nothing else, and the public headers.
func TestSharedSlideshowPolicy(t *testing.T) {
	f := newShareFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{})
	response, body := f.h.newSession(t).get("/s/" + code + "/slideshow?play=1")
	if response.StatusCode != http.StatusOK {
		t.Fatal("slideshow", response.StatusCode)
	}
	assertGuestHeaders(t, response, "slideshow")
	policy := response.Header.Get("Content-Security-Policy")
	for _, want := range []string{"script-src 'self'", "connect-src 'self'", "form-action 'self'", "media-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(policy, want) {
			t.Errorf("slideshow policy %q lacks %s", policy, want)
		}
	}
	if strings.Count(body, "<script") != 1 || !strings.Contains(body, `<script src="/static/js/slideshow.js" defer></script>`) {
		t.Fatal("the guest slideshow loads other scripts or none", body)
	}
	if strings.Contains(body, "theme.js") || strings.Contains(body, "htmx") || strings.Contains(body, "csrf") {
		t.Fatal("the guest slideshow carries member chrome", body)
	}
}

// Album pages, files and the summary of a working link all carry the
// public headers, and a file the link cannot show answers within them.
func TestShareLinkRoutesCarryPublicHeaders(t *testing.T) {
	f := newShareFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{"allow_download": {"1"}})
	guest := f.h.newSession(t)
	for _, c := range []struct {
		path   string
		status int
	}{
		{"/s/" + code + "/", http.StatusOK},
		{"/s/" + code + "/?page=2", http.StatusOK},
		{"/s/" + code + "/summary", http.StatusOK},
		{"/s/" + code + "/download", http.StatusOK},
		{"/s/" + code + "/f/" + f.ids["owner-members"] + "/preview", http.StatusOK},
		{"/s/" + code + "/f/" + f.ids["owner-members"] + "/raw", http.StatusOK},
		{"/s/" + code + "/f/" + f.ids["guest-private"] + "/thumb", http.StatusNotFound},
	} {
		response, body := guest.get(c.path)
		if response.StatusCode != c.status {
			t.Errorf("%s answered %d, want %d", c.path, response.StatusCode, c.status)
		}
		assertGuestHeaders(t, response, c.path)
		if strings.Contains(body, "<script") {
			t.Errorf("%s carries a script", c.path)
		}
	}
}

// A link is handed out as /s/<code>. A working one is sent on to its album
// page at /s/<code>/, keeping the page number, under the public headers; one
// that does not work answers the neutral page there and then.
func TestShareLinkAddressLeadsToTheAlbumPage(t *testing.T) {
	f := newShareFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{})
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for path, want := range map[string]string{
		"/s/" + code:             "/s/" + code + "/",
		"/s/" + code + "?page=2": "/s/" + code + "/?page=2",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			request, err := http.NewRequest(method, f.h.server.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := noFollow.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			mustClose(t, response.Body)
			if response.StatusCode != http.StatusPermanentRedirect || response.Header.Get("Location") != want {
				t.Errorf("%s %s: %d to %q, want %q", method, path, response.StatusCode, response.Header.Get("Location"), want)
			}
			assertGuestHeaders(t, response, path)
		}
	}
	revoked := f.makeLink(t, f.ownerS, url.Values{})
	if err := f.h.srv.shareLinks.Revoke(t.Context(), sharelink.Actor{Owner: true}, f.links(t)[0].ID); err != nil {
		t.Fatal(err)
	}
	response, err := noFollow.Get(f.h.server.URL + "/s/" + revoked)
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, response.Body)
	mustClose(t, response.Body)
	_, unavailable := f.h.newSession(t).get("/s/shr_000000000000_00000000000000000000000000000000/")
	if response.StatusCode != http.StatusNotFound || body != unavailable {
		t.Fatal("a revoked link's address does not answer the neutral page", response.StatusCode)
	}
}

// The owner sees every member's links, can revoke any of them, and can turn
// sharing by link off for the whole instance and on again.
func TestOwnerManagesEveryMembersLinks(t *testing.T) {
	f := newShareFixture(t)
	ownerCode := f.makeLink(t, f.ownerS, url.Values{"label": {"owner's note"}})
	theirs, err := f.h.store.CreateAlbum(t.Context(), f.contributor.ID, store.AlbumInput{Title: "Contributor <album>", Visibility: models.VisibilityMembers})
	if err != nil {
		t.Fatal(err)
	}
	contributor := f.h.sessionFor(t, f.contributor.ID)
	response, body := contributor.post("/a/"+theirs.Slug+"/links", url.Values{})
	if response.StatusCode != http.StatusOK {
		t.Fatal("contributor link", response.StatusCode)
	}
	theirCode := shareCodePattern.FindStringSubmatch(body)[1]

	// Members do not reach the owner's page or its actions.
	for _, s := range []*session{f.ownerS, contributor} {
		if response, _ := s.get("/admin/share-links"); response.StatusCode != http.StatusForbidden {
			t.Errorf("a member opened the owner's page: %d", response.StatusCode)
		}
		if response, _ := s.post("/admin/share-links", url.Values{}); response.StatusCode != http.StatusForbidden {
			t.Errorf("a member turned sharing off: %d", response.StatusCode)
		}
	}
	if on, _ := f.h.store.ShareLinksEnabled(t.Context()); !on {
		t.Fatal("a member's refused post turned sharing off")
	}

	admin := f.h.provisionAdmin("link-owner")
	adminS := f.h.sessionFor(t, admin.ID)
	response, page := adminS.get("/admin/share-links")
	if response.StatusCode != http.StatusOK {
		t.Fatal("owner page", response.StatusCode)
	}
	for _, want := range []string{"Family &lt;b&gt;reunion&lt;/b&gt;", "Contributor &lt;album&gt;", "album-owner", "share-contributor",
		"owner&#39;s note", `name="enabled" value="1" checked`, `action="/admin/share-links"`, "(2 working)", `href="/admin/share-links"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the owner's page lacks %q", want)
		}
	}
	if strings.Contains(page, ownerCode) || strings.Contains(page, theirCode) {
		t.Fatal("the owner's page shows a token")
	}

	// Without the form's token nothing changes.
	request, err := http.NewRequest(http.MethodPost, f.h.server.URL+"/admin/share-links", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := adminS.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, resp.Body)
	if on, _ := f.h.store.ShareLinksEnabled(t.Context()); resp.StatusCode != http.StatusForbidden || !on {
		t.Fatal("the switch changed without a CSRF token", resp.StatusCode, on)
	}

	// Off: no link works, none can be made, and members are told why.
	if response, _ := adminS.post("/admin/share-links", url.Values{}); response.StatusCode != http.StatusSeeOther {
		t.Fatal("turn off", response.StatusCode)
	}
	guest := f.h.newSession(t)
	for _, code := range []string{ownerCode, theirCode} {
		if response, body := guest.get("/s/" + code + "/"); response.StatusCode != http.StatusNotFound || !strings.Contains(body, sharelink.UnavailableTitle) {
			t.Errorf("a link works while sharing is off: %d", response.StatusCode)
		}
	}
	response, body = f.ownerS.post("/a/"+f.album.Slug+"/links", url.Values{})
	if response.StatusCode != http.StatusConflict || shareCodePattern.MatchString(body) || !strings.Contains(body, "turned off sharing albums by link") {
		t.Fatal("a link was made while sharing is off", response.StatusCode)
	}
	if _, page := f.ownerS.get("/a/" + f.album.Slug); strings.Contains(page, `action="/a/`+f.album.Slug+`/links"`) || !strings.Contains(page, "turned off sharing albums by link") {
		t.Fatal("the album panel still offers the form while sharing is off")
	}
	f.h.srv.folkweaveURL = "https://example.org"
	if _, page := f.ownerS.get("/a/" + f.album.Slug); strings.Contains(page, "Share to Folkweave") {
		t.Fatal("Share to Folkweave is offered while sharing is off")
	}
	if response, _ := f.ownerS.post("/a/"+f.album.Slug+"/folkweave", url.Values{}); response.StatusCode != http.StatusSeeOther || len(f.links(t)) != 1 {
		t.Fatal("Share to Folkweave made a link while sharing is off", response.StatusCode, len(f.links(t)))
	}
	if _, page := adminS.get("/admin/share-links"); !strings.Contains(page, "Sharing by link is off") || strings.Contains(page, `value="1" checked`) {
		t.Fatal("the owner's page does not show sharing as off")
	}

	// On again: the links work again.
	if response, _ := adminS.post("/admin/share-links", url.Values{"enabled": {"1"}}); response.StatusCode != http.StatusSeeOther {
		t.Fatal("turn on", response.StatusCode)
	}
	for _, code := range []string{ownerCode, theirCode} {
		if response, _ := guest.get("/s/" + code + "/"); response.StatusCode != http.StatusOK {
			t.Errorf("a link did not come back: %d", response.StatusCode)
		}
	}

	// The owner revokes another member's link; unknown ids are not found.
	links, err := f.h.store.AlbumLinks().List(t.Context(), sharelink.Filter{Member: f.contributor.ID})
	if err != nil || len(links) != 1 {
		t.Fatal(links, err)
	}
	if response, _ := contributor.post(fmt.Sprintf("/admin/share-links/%d/revoke", links[0].ID), url.Values{}); response.StatusCode != http.StatusForbidden {
		t.Fatal("a member used the owner's revoke", response.StatusCode)
	}
	for _, id := range []string{"0", "-3", "x", "99999999999999999999", fmt.Sprint(links[0].ID + 1000)} {
		if response, _ := adminS.post("/admin/share-links/"+id+"/revoke", url.Values{}); response.StatusCode != http.StatusNotFound {
			t.Errorf("revoke %s: %d", id, response.StatusCode)
		}
	}
	if response, _ := adminS.post(fmt.Sprintf("/admin/share-links/%d/revoke", links[0].ID), url.Values{}); response.StatusCode != http.StatusSeeOther {
		t.Fatal("owner revoke", response.StatusCode)
	}
	if response, _ := guest.get("/s/" + theirCode + "/"); response.StatusCode != http.StatusNotFound {
		t.Fatal("the revoked link still works", response.StatusCode)
	}
	if response, _ := guest.get("/s/" + ownerCode + "/"); response.StatusCode != http.StatusOK {
		t.Fatal("revoking one link stopped another", response.StatusCode)
	}
	if _, page := adminS.get("/admin/share-links"); !strings.Contains(page, `data-status="revoked"`) {
		t.Fatal("the revoked link is not listed as revoked")
	}
}
