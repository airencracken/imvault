// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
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

// postWithoutCSRF posts form as the session with no CSRF field at all.
func postWithoutCSRF(t *testing.T, s *session, path string, form url.Values) int {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, s.h.server.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := s.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, response.Body)
	return response.StatusCode
}

// memberLinkFixture is a harness whose first two accounts are ordinary
// members, as sharelinktest expects, with three albums the first one owns.
func memberLinkFixture(t *testing.T) (*harness, [2]*models.User, [3]*models.Album) {
	t.Helper()
	h := newHarness(t)
	members := [2]*models.User{h.seedUser("link-member-a"), h.seedUser("link-member-b")}
	if members[0].ID != sharelinktest.MemberA || members[1].ID != sharelinktest.MemberB || members[0].IsAdmin() || members[1].IsAdmin() {
		t.Fatalf("fixture: members are %d (%s) and %d (%s)", members[0].ID, members[0].Role, members[1].ID, members[1].Role)
	}
	var albums [3]*models.Album
	for i := range albums {
		album, err := h.store.CreateAlbum(t.Context(), members[0].ID, store.AlbumInput{
			Title: fmt.Sprintf("Holiday <%d>", i), Visibility: models.VisibilityMembers})
		if err != nil {
			t.Fatal(err)
		}
		albums[i] = album
	}
	return h, members, albums
}

// "Revoke all my links" keeps comfylib's promises on Imvault's real route,
// session, CSRF check and store.
func TestMemberRevokeAllContract(t *testing.T) {
	h, members, albums := memberLinkFixture(t)
	sessions := map[int64]*session{}
	for _, member := range members {
		sessions[member.ID] = h.sessionFor(t, member.ID)
	}
	var items [3]sharelink.Item
	for i, album := range albums {
		items[i] = store.AlbumLinkItem(album.ID)
	}
	sharelinktest.CheckRevokeAll(t, sharelinktest.RevokeAllSetup{
		Store: h.store.AlbumLinks(),
		Items: items,
		Post: func(t *testing.T, member int64, form url.Values, csrf bool) int {
			s := sessions[member]
			if !csrf {
				return postWithoutCSRF(t, s, "/share-links/revoke-all", form)
			}
			response, _ := s.post("/share-links/revoke-all", form)
			return response.StatusCode
		},
		Disable: func(t *testing.T) {
			if err := h.store.SetShareLinksEnabled(t.Context(), false); err != nil {
				t.Fatal(err)
			}
		},
	})
}

// The page lists only the member's own links, across albums, and offers
// "Revoke all my links" only while one of them works.
func TestMemberShareLinksPage(t *testing.T) {
	h, members, albums := memberLinkFixture(t)
	mine, theirs := h.sessionFor(t, members[0].ID), h.sessionFor(t, members[1].ID)

	// Signed out, the page and its actions ask for a sign-in.
	anon := h.newSession(t)
	if response, _ := anon.get("/share-links"); response.StatusCode < 300 || response.StatusCode >= 400 {
		t.Errorf("a visitor reached the page: %d", response.StatusCode)
	}

	response, page := mine.get("/share-links")
	if response.StatusCode != http.StatusOK {
		t.Fatal("empty page", response.StatusCode)
	}
	for _, want := range []string{"<h1>Your share links</h1>", "You have not shared an album by link yet.", `href="/share-links" aria-current="page"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the empty page lacks %q", want)
		}
	}
	if strings.Contains(page, `action="/share-links/revoke-all"`) {
		t.Error("the empty page offers to revoke all links")
	}

	// Links on two albums, one on an album that is then deleted, and one of
	// another member's.
	codes := []string{}
	for i, album := range albums {
		response, body := mine.post("/a/"+album.Slug+"/links", url.Values{"label": {fmt.Sprintf("note %d", i)}})
		if response.StatusCode != http.StatusOK {
			t.Fatal("make link", response.StatusCode)
		}
		codes = append(codes, shareCodePattern.FindStringSubmatch(body)[1])
		if !strings.Contains(body, `class="album-links-all" href="/share-links"`) {
			t.Error("the album panel does not lead to all your share links")
		}
	}
	if err := h.store.DeleteAlbum(t.Context(), albums[2].ID); err != nil {
		t.Fatal(err)
	}
	other, err := h.store.CreateAlbum(t.Context(), members[1].ID, store.AlbumInput{Title: "Not yours", Visibility: models.VisibilityMembers})
	if err != nil {
		t.Fatal(err)
	}
	if response, _ := theirs.post("/a/"+other.Slug+"/links", url.Values{"label": {"their note"}}); response.StatusCode != http.StatusOK {
		t.Fatal("their link", response.StatusCode)
	}

	_, page = mine.get("/share-links")
	for _, want := range []string{"Holiday &lt;0&gt;", "Holiday &lt;1&gt;", "note 0", "note 1",
		`href="/a/` + albums[0].Slug + `#share-links"`, `action="/share-links/revoke-all"`, `name="csrf_token"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, unwanted := range []string{"Not yours", "their note", "link-member-b", "Holiday &lt;2&gt;", "note 2"} {
		if strings.Contains(page, unwanted) {
			t.Errorf("the page shows %q", unwanted)
		}
	}
	for _, code := range codes {
		if strings.Contains(page, code) {
			t.Fatal("the page shows a token")
		}
	}
}

// One revoke from the page stops only the member's own link; another
// member's link answers as an unknown one, and a post without the form's
// token changes nothing.
func TestMemberShareLinkRevoke(t *testing.T) {
	h, members, albums := memberLinkFixture(t)
	mine, theirs := h.sessionFor(t, members[0].ID), h.sessionFor(t, members[1].ID)
	links := h.store.AlbumLinks()
	now := time.Now().UTC().Truncate(time.Second)
	mintFor := func(member int64) sharelink.Link {
		minted := store.AlbumLinkScheme.New()
		link, err := links.Create(t.Context(), sharelink.Link{Item: store.AlbumLinkItem(albums[0].ID), Member: member,
			Key: minted.Key, Created: now, Expires: now.Add(time.Hour)}, store.AlbumLinkLimits(store.AlbumLinkItem(albums[0].ID)))
		if err != nil {
			t.Fatal(err)
		}
		return link
	}
	own, others := mintFor(members[0].ID), mintFor(members[1].ID)
	revoked := func(link sharelink.Link) bool {
		got, err := links.Lookup(t.Context(), link.Key)
		if err != nil {
			t.Fatal(err)
		}
		return !got.Revoked.IsZero()
	}

	if status := postWithoutCSRF(t, mine, fmt.Sprintf("/share-links/%d/revoke", own.ID), url.Values{}); status != http.StatusForbidden || revoked(own) {
		t.Fatal("a revoke without CSRF", status)
	}
	for _, path := range []string{fmt.Sprintf("/share-links/%d/revoke", others.ID), "/share-links/0/revoke",
		"/share-links/-1/revoke", "/share-links/abc/revoke", "/share-links/99999999999999999999/revoke"} {
		if response, _ := mine.post(path, url.Values{"member": {fmt.Sprint(members[1].ID)}}); response.StatusCode != http.StatusNotFound {
			t.Errorf("%s answered %d", path, response.StatusCode)
		}
	}
	if revoked(others) {
		t.Fatal("a member revoked another member's link")
	}
	response, _ := mine.post(fmt.Sprintf("/share-links/%d/revoke", own.ID), url.Values{})
	if response.StatusCode != http.StatusSeeOther || !strings.HasPrefix(response.Header.Get("Location"), "/share-links?") || !revoked(own) {
		t.Fatal("revoke own link", response.StatusCode, response.Header.Get("Location"))
	}
	_, page := mine.get(response.Header.Get("Location"))
	if !strings.Contains(page, "Link revoked.") {
		t.Error("the page does not confirm the revoke")
	}
	// The other member can still revoke theirs.
	if response, _ := theirs.post(fmt.Sprintf("/share-links/%d/revoke", others.ID), url.Values{}); response.StatusCode != http.StatusSeeOther || !revoked(others) {
		t.Fatal("their own revoke", response.StatusCode)
	}
}

// Revoke all asks for the ticked box, reports how many links stopped, and
// tells the member while sharing is off that they can still revoke.
func TestMemberRevokeAllFlow(t *testing.T) {
	h, members, albums := memberLinkFixture(t)
	mine := h.sessionFor(t, members[0].ID)
	for _, album := range albums[:2] {
		if response, _ := mine.post("/a/"+album.Slug+"/links", url.Values{}); response.StatusCode != http.StatusOK {
			t.Fatal("make link", response.StatusCode)
		}
	}
	working := func() int {
		n, err := h.srv.shareLinks.WorkingMine(t.Context(), sharelink.Actor{Member: members[0].ID})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	response, _ := mine.post("/share-links/revoke-all", url.Values{"confirm": {"yes"}})
	if response.StatusCode != http.StatusSeeOther || working() != 2 {
		t.Fatal("an unconfirmed revoke-all", response.StatusCode, working())
	}
	_, page := mine.get(response.Header.Get("Location"))
	if !strings.Contains(page, sharelink.ErrNotConfirmed.Error()) || !strings.Contains(page, `role="alert"`) {
		t.Error("the page does not say the box must be ticked")
	}

	if err := h.store.SetShareLinksEnabled(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	_, page = mine.get("/share-links")
	if !strings.Contains(page, "You can still revoke them.") || !strings.Contains(page, `action="/share-links/revoke-all"`) {
		t.Error("with sharing off the page does not offer to revoke")
	}

	response, _ = mine.post("/share-links/revoke-all", url.Values{sharelink.FieldConfirm: {"1"}})
	if response.StatusCode != http.StatusSeeOther || working() != 0 {
		t.Fatal("a confirmed revoke-all", response.StatusCode, working())
	}
	_, page = mine.get(response.Header.Get("Location"))
	if !strings.Contains(page, strings.ReplaceAll(sharelink.RevokedNotice(2), "'", "&#39;")) {
		t.Errorf("the page does not report two revoked links")
	}
	if strings.Contains(page, `action="/share-links/revoke-all"`) {
		t.Error("the page still offers to revoke all links with none working")
	}
}

// A link on an album the member no longer administers still lists, so they
// can see what was shared, but without the album's title or address.
func TestMemberShareLinksHideAlbumsTheyNoLongerAdminister(t *testing.T) {
	h, _, albums := memberLinkFixture(t)
	admin := h.provisionAdmin("link-admin")
	h.provisionAdmin("link-admin-two") // the last administrator cannot be demoted
	adminS := h.sessionFor(t, admin.ID)
	if response, _ := adminS.post("/a/"+albums[0].Slug+"/links", url.Values{"label": {"made as admin"}}); response.StatusCode != http.StatusOK {
		t.Fatal("admin link", response.StatusCode)
	}
	_, page := adminS.get("/share-links")
	if !strings.Contains(page, "Holiday &lt;0&gt;") {
		t.Fatal("an administrator's own page lacks the album")
	}
	if err := h.store.SetUserRole(t.Context(), admin.ID, models.RoleMember); err != nil {
		t.Fatal(err)
	}
	_, page = adminS.get("/share-links")
	if strings.Contains(page, "Holiday &lt;0&gt;") || strings.Contains(page, "/a/"+albums[0].Slug) ||
		!strings.Contains(page, "A removed album") || !strings.Contains(page, "made as admin") {
		t.Fatal("a demoted administrator's page still names the album", page)
	}
}
