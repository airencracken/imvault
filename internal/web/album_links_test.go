// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/quick"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/airencracken/comfylib/sharelink"
	"github.com/airencracken/comfylib/token"

	"imvault/internal/models"
	"imvault/internal/store"
)

var shareCodePattern = regexp.MustCompile(`/s/(shr_[A-Za-z0-9]+_[A-Za-z0-9]+)`)

// shareFixture is a members-only album that two accounts contribute to.
type shareFixture struct {
	h           *harness
	owner       *models.User
	contributor *models.User
	album       *models.Album
	ownerS      *session
	ids         map[string]string
}

func newShareFixture(t *testing.T) shareFixture {
	t.Helper()
	h, owner, _ := setupAlbumPage(t)
	contributor := h.seedUser("share-contributor")
	album, err := h.store.CreateAlbum(t.Context(), owner.ID, store.AlbumInput{
		Title: "Family <b>reunion</b>", Description: "Everybody's photos", Visibility: models.VisibilityMembers, Access: models.AlbumAccessMembers,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	expired := now.Add(-time.Hour)
	ids := map[string]string{}
	upload := func(user *models.User, name, visibility string, data []byte) {
		_, raw := h.apiUpload(h.seedKey(user.ID, name, nil), map[string]string{"visibility": visibility}, map[string][]byte{name + ".jpg": data})
		uploaded := decodeUpload(t, raw)
		if len(uploaded.Files) != 1 {
			t.Fatalf("upload %s: %s", name, raw)
		}
		ids[name] = uploaded.Files[0].ID
		if err := h.store.AddFileToAlbum(t.Context(), album.ID, ids[name]); err != nil {
			t.Fatal(err)
		}
		// Uploads land within a second; space them so "newest" is defined.
		if _, err := h.store.DB().ExecContext(t.Context(), `UPDATE album_files SET added_at = ? WHERE file_id = ?`, now.Unix()+int64(len(ids)), ids[name]); err != nil {
			t.Fatal(err)
		}
	}
	// Uploaded through the real pipeline so renditions exist. The owner's
	// private photo carries a location.
	upload(owner, "owner-private", "private", jpegWithLocation(t))
	upload(owner, "owner-members", "members", pngFixture(t, 30, 31))
	upload(contributor, "guest-members", "members", pngFixture(t, 32, 30))
	upload(contributor, "guest-private", "private", pngFixture(t, 33, 30))
	upload(contributor, "guest-public", "public", pngFixture(t, 34, 30))
	for _, name := range []string{"owner-expired", "owner-trashed", "outside-album"} {
		ids[name] = name
	}
	seedAlbumPageFile(t, h, owner.ID, "owner-expired", now, models.VisibilityPublic, &expired, album)
	seedAlbumPageFile(t, h, owner.ID, "owner-trashed", now, models.VisibilityPublic, nil, album)
	if err := h.store.TrashFile(t.Context(), "owner-trashed", owner.ID, now); err != nil {
		t.Fatal(err)
	}
	seedAlbumPageFile(t, h, owner.ID, "outside-album", now, models.VisibilityPrivate, nil, nil)
	return shareFixture{h: h, owner: owner, contributor: contributor, album: album, ownerS: h.sessionFor(t, owner.ID), ids: ids}
}

// makeLink creates a share link as the session and returns its code.
func (f shareFixture) makeLink(t *testing.T, s *session, form url.Values) string {
	t.Helper()
	response, body := s.post("/a/"+f.album.Slug+"/links", form)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("make link: %d %s", response.StatusCode, body)
	}
	match := shareCodePattern.FindStringSubmatch(body)
	if match == nil {
		t.Fatal("the new link was not shown", body)
	}
	return match[1]
}

// links lists the album's links, newest first.
func (f shareFixture) links(t *testing.T) []sharelink.Link {
	t.Helper()
	links, err := f.h.store.AlbumLinks().List(t.Context(), sharelink.Filter{Item: store.AlbumLinkItem(f.album.ID)})
	if err != nil {
		t.Fatal(err)
	}
	return links
}

func assertGuestHeaders(t *testing.T, response *http.Response, path string) {
	t.Helper()
	policy := response.Header.Get("Content-Security-Policy")
	if response.Header.Get("Cache-Control") != "no-store" ||
		response.Header.Get("Referrer-Policy") != "no-referrer" ||
		response.Header.Get("X-Robots-Tag") != "noindex, nofollow" ||
		response.Header.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(policy, "default-src 'none'") || strings.Contains(policy, "unsafe") {
		t.Fatalf("%s lacks guest headers: %v", path, response.Header)
	}
}

func TestShareLinkShowsOnlyWhatItsCreatorMayShare(t *testing.T) {
	f := newShareFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{"label": {"for <i>Grandma</i>"}, "lifetime": {"30"}})

	_, page := f.ownerS.get("/a/" + f.album.Slug)
	if !strings.Contains(page, "for &lt;i&gt;Grandma&lt;/i&gt;") || !strings.Contains(page, "Share by link (1 working)") {
		t.Fatal("owner's panel does not list the escaped label and working count", page)
	}
	if strings.Contains(page, code) {
		t.Fatal("the full code is shown again after it was made")
	}

	guest := f.h.newSession(t)
	response, body := guest.get("/s/" + code + "/")
	if response.StatusCode != http.StatusOK {
		t.Fatal("guest could not open the link", response.StatusCode, body)
	}
	assertGuestHeaders(t, response, "/s/code")
	if strings.Contains(body, "<script") || strings.Contains(response.Header.Get("Content-Security-Policy"), "script-src") {
		t.Fatal("the guest page runs script", body)
	}
	if strings.Contains(body, "Grandma") || strings.Contains(body, "csrf") || strings.Contains(body, `href="/login"`) {
		t.Fatal("the guest page shows the private note or member chrome", body)
	}
	if !strings.Contains(body, "Family &lt;b&gt;reunion&lt;/b&gt;") || !strings.Contains(body, "This link works until") {
		t.Fatal("guest page lacks the escaped title or the deadline", body)
	}
	for _, shown := range []string{"owner-private", "owner-members", "guest-public"} {
		if !strings.Contains(body, `src="f/`+f.ids[shown]+`/thumb`) {
			t.Errorf("%s should be shown through the link", shown)
		}
	}
	for _, hidden := range []string{"guest-members", "guest-private", "owner-expired", "owner-trashed", "outside-album"} {
		if strings.Contains(body, f.ids[hidden]) {
			t.Errorf("%s leaked through the link", hidden)
		}
	}
	if strings.Contains(body, `href="/f/`) || strings.Contains(body, `src="/f/`) {
		t.Fatal("the guest page points at the signed-in file routes", body)
	}

	for _, name := range []string{"owner-private", "owner-members", "guest-public"} {
		for _, kind := range []string{"thumb", "preview", "raw"} {
			path := "/s/" + code + "/f/" + f.ids[name] + "/" + kind
			response, data := guest.getBytes(path)
			if response.StatusCode != http.StatusOK {
				t.Errorf("%s %s: %d", name, kind, response.StatusCode)
				continue
			}
			assertGuestHeaders(t, response, path)
			if strings.Contains(string(data), gpsMarker) {
				t.Errorf("%s %s reached the guest with its location", name, kind)
			}
		}
	}
	// The owner still has the location in their own original, which is what
	// makes stripping it for guests matter.
	if _, own := f.ownerS.getBytes("/f/" + f.ids["owner-private"] + "/raw"); !strings.Contains(string(own), gpsMarker) {
		t.Fatal("fixture: the owner's original has no location to protect")
	}
	for _, name := range []string{"guest-members", "guest-private", "owner-expired", "owner-trashed", "outside-album", "no-such-file", "..%2fowner-private"} {
		id := f.ids[name]
		if id == "" {
			id = name
		}
		for _, kind := range []string{"thumb", "preview", "raw"} {
			if response, _ := guest.getBytes("/s/" + code + "/f/" + id + "/" + kind); response.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s through the link: %d", name, kind, response.StatusCode)
			}
		}
	}
	// The link grants nothing outside its own routes.
	if response, _ := guest.getBytes("/f/" + f.ids["owner-private"] + "/thumb"); response.StatusCode != http.StatusNotFound {
		t.Fatal("the link leaked into the signed-in file route", response.StatusCode)
	}
	if response, _ := guest.get("/a/" + f.album.Slug); response.StatusCode == http.StatusOK {
		t.Fatal("the album page opened without an account")
	}
}

func TestShareLinkSummaryContract(t *testing.T) {
	f := newShareFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}})
	guest := f.h.newSession(t)
	response, body := guest.get("/s/" + code + "/summary")
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "application/json") {
		t.Fatal("summary", response.StatusCode, response.Header, body)
	}
	assertGuestHeaders(t, response, "summary")
	var summary map[string]any
	if err := json.Unmarshal([]byte(body), &summary); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(summary))
	for key := range summary {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if want := []string{"description", "expires_at", "file_count", "more", "tiles", "title", "url"}; !slices.Equal(keys, want) {
		t.Fatalf("summary keys %v, want %v", keys, want)
	}
	if summary["title"] != "Family <b>reunion</b>" || summary["file_count"] != float64(3) || summary["more"] != float64(0) {
		t.Fatal("summary values", summary)
	}
	if !strings.HasSuffix(summary["url"].(string), "/s/"+code) {
		t.Fatal("summary url", summary["url"])
	}
	expires, err := time.Parse(time.RFC3339, summary["expires_at"].(string))
	if err != nil || expires.Before(time.Now().Add(6*24*time.Hour)) || expires.After(time.Now().Add(8*24*time.Hour)) {
		t.Fatal("summary expiry", summary["expires_at"], err)
	}
	tiles := summary["tiles"].([]any)
	if len(tiles) != 3 {
		t.Fatal("summary tiles", tiles)
	}
	for _, tile := range tiles {
		u, err := url.Parse(tile.(string))
		if err != nil || !u.IsAbs() || !strings.HasPrefix(u.Path, "/s/"+code+"/f/") || !strings.HasSuffix(u.Path, "/thumb") {
			t.Fatal("tile is not an absolute share link thumbnail", tile)
		}
		if strings.Contains(u.Path, f.ids["guest-members"]) || strings.Contains(u.Path, f.ids["guest-private"]) {
			t.Fatal("summary tile leaked a contributor's file", tile)
		}
	}
	if !strings.Contains(tiles[0].(string), f.ids["guest-public"]) {
		t.Fatal("tiles are not newest first", tiles)
	}
}

func TestShareLinkStopsWorking(t *testing.T) {
	type stop struct {
		name   string
		action func(t *testing.T, f shareFixture, code string)
	}
	paths := func(code string) []string {
		return []string{"/s/" + code, "/s/" + code + "/summary"}
	}
	for _, c := range []stop{
		{"revoked", func(t *testing.T, f shareFixture, _ string) {
			links := f.links(t)
			if len(links) != 1 {
				t.Fatal(links)
			}
			response, body := f.ownerS.post(fmt.Sprintf("/a/%s/links/%d/revoke", f.album.Slug, links[0].ID), url.Values{})
			if response.StatusCode != http.StatusOK || !strings.Contains(body, "Revoked") {
				t.Fatal("revoke", response.StatusCode, body)
			}
		}},
		{"expired", func(t *testing.T, f shareFixture, _ string) {
			if _, err := f.h.store.DB().ExecContext(t.Context(), `UPDATE album_links SET created_at = created_at - 100, expires_at = ?`, time.Now().Unix()-1); err != nil {
				t.Fatal(err)
			}
		}},
		{"sharing turned off", func(t *testing.T, f shareFixture, _ string) {
			if err := f.h.store.SetShareLinksEnabled(t.Context(), false); err != nil {
				t.Fatal(err)
			}
		}},
		{"creator disabled", func(t *testing.T, f shareFixture, _ string) {
			if err := f.h.store.SetUserDisabled(t.Context(), f.owner.ID, true); err != nil {
				t.Fatal(err)
			}
		}},
		{"album deleted", func(t *testing.T, f shareFixture, _ string) {
			if err := f.h.store.DeleteAlbum(t.Context(), f.album.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"creator deleted", func(t *testing.T, f shareFixture, _ string) {
			if err := f.h.store.DeleteUser(t.Context(), f.owner.ID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newShareFixture(t)
			code := f.makeLink(t, f.ownerS, url.Values{})
			guest := f.h.newSession(t)
			if response, _ := guest.get("/s/" + code + "/"); response.StatusCode != http.StatusOK {
				t.Fatal("link did not work to begin with", response.StatusCode)
			}
			c.action(t, f, code)
			for _, path := range append(paths(code), "/s/"+code+"/f/"+f.ids["owner-private"]+"/thumb") {
				response, body := guest.get(path)
				if response.StatusCode != http.StatusNotFound {
					t.Errorf("%s still answers %d after %s", path, response.StatusCode, c.name)
				}
				if strings.HasSuffix(path, code) && !strings.Contains(body, sharelink.UnavailableTitle) {
					t.Errorf("%s does not explain itself", path)
				}
				assertGuestHeaders(t, response, path)
			}
		})
	}
}

func TestShareLinkFromADemotedAdministratorStops(t *testing.T) {
	f := newShareFixture(t)
	admin := f.h.provisionAdmin("share-admin")
	code := f.makeLink(t, f.h.sessionFor(t, admin.ID), url.Values{})
	guest := f.h.newSession(t)
	_, body := guest.get("/s/" + code + "/")
	// An administrator's link shows the administrator's own files and public
	// ones: none of the owner's private photos.
	if strings.Contains(body, f.ids["owner-private"]) || !strings.Contains(body, f.ids["guest-public"]) {
		t.Fatal("an administrator's link showed the wrong files", body)
	}
	f.h.provisionAdmin("share-admin-two") // the last administrator cannot be demoted
	if err := f.h.store.SetUserRole(t.Context(), admin.ID, models.RoleMember); err != nil {
		t.Fatal(err)
	}
	if response, _ := guest.get("/s/" + code + "/"); response.StatusCode != http.StatusNotFound {
		t.Fatal("a demoted administrator's link still works", response.StatusCode)
	}
}

func TestShareLinkPermissions(t *testing.T) {
	f := newShareFixture(t)
	moderator := f.h.seedUser("share-moderator")
	if err := f.h.store.SetUserRole(t.Context(), moderator.ID, models.RoleModerator); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]*session{
		"contributor": f.h.sessionFor(t, f.contributor.ID),
		"moderator":   f.h.sessionFor(t, moderator.ID),
	} {
		if response, body := s.post("/a/"+f.album.Slug+"/links", url.Values{}); response.StatusCode != http.StatusForbidden || shareCodePattern.MatchString(body) {
			t.Errorf("%s made a link: %d", name, response.StatusCode)
		}
		if _, page := s.get("/a/" + f.album.Slug); strings.Contains(page, "Share by link") {
			t.Errorf("%s is offered the share panel", name)
		}
	}
	anonymous := f.h.newSession(t)
	if response, _ := anonymous.post("/a/"+f.album.Slug+"/links", url.Values{}); response.StatusCode == http.StatusOK {
		t.Fatal("an anonymous visitor made a link")
	}

	code := f.makeLink(t, f.ownerS, url.Values{})
	links := f.links(t)
	other, err := f.h.store.CreateAlbum(t.Context(), f.contributor.ID, store.AlbumInput{Title: "Contributor's own", Visibility: models.VisibilityMembers})
	if err != nil {
		t.Fatal(err)
	}
	contributor := f.h.sessionFor(t, f.contributor.ID)
	// Revoking through an album one controls must not reach another album's link.
	if response, _ := contributor.post(fmt.Sprintf("/a/%s/links/%d/revoke", other.Slug, links[0].ID), url.Values{}); response.StatusCode != http.StatusNotFound {
		t.Fatal("revoked a link through the wrong album", response.StatusCode)
	}
	if response, _ := contributor.post(fmt.Sprintf("/a/%s/links/%d/revoke", f.album.Slug, links[0].ID), url.Values{}); response.StatusCode != http.StatusForbidden {
		t.Fatal("a contributor revoked the owner's link", response.StatusCode)
	}
	if response, _ := f.h.newSession(t).get("/s/" + code + "/"); response.StatusCode != http.StatusOK {
		t.Fatal("the link stopped working after refused revocations")
	}
	// A missing CSRF token is refused before anything is made.
	request, err := http.NewRequest(http.MethodPost, f.h.server.URL+"/a/"+f.album.Slug+"/links", strings.NewReader("lifetime=7"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := f.ownerS.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, response.Body)
	if response.StatusCode != http.StatusForbidden {
		t.Fatal("a link was made without a CSRF token", response.StatusCode)
	}
	if links := f.links(t); len(links) != 1 {
		t.Fatal("refused requests made links", len(links))
	}
}

func TestShareLinkRejectsAdversarialInput(t *testing.T) {
	f := newShareFixture(t)
	for _, form := range []url.Values{
		{"lifetime": {"-1"}}, {"lifetime": {"366"}}, {"lifetime": {"100000000000"}}, {"lifetime": {"abc"}}, {"lifetime": {"0.5"}},
		{"lifetime": {"0"}}, {"lifetime": {"07"}}, {"lifetime": {"14"}}, {"lifetime": {"+7"}}, {"lifetime": {"7days"}},
		{"days": {"14"}}, {"days": {"-1"}},
		{"lifetime": {"7"}, "label": {strings.Repeat("x", 81)}},
		{"lifetime": {"7"}, "label": {strings.Repeat("é", 81)}},
		{"lifetime": {"7"}, "label": {"bad \xff utf-8"}},
	} {
		response, body := f.ownerS.post("/a/"+f.album.Slug+"/links", form)
		if response.StatusCode != http.StatusUnprocessableEntity || shareCodePattern.MatchString(body) {
			t.Errorf("%v: %d", form, response.StatusCode)
		}
	}
	if links := f.links(t); len(links) != 0 {
		t.Fatal("invalid forms made links", len(links))
	}

	// Control characters and direction overrides are taken out of a note;
	// what is left must still fit.
	f.makeLink(t, f.ownerS, url.Values{"label": {"for\u202e Gran\x00dma\u2066\n" + strings.Repeat("é", 60)}})
	if note := f.links(t)[0].Note; note != "for Gran dma "+strings.Repeat("é", 60) {
		t.Fatalf("the note kept invisible characters: %q", note)
	}
	code := f.makeLink(t, f.ownerS, url.Values{"label": {strings.Repeat("é", 80)}})
	key, err := store.AlbumLinkScheme.Parse(code)
	if err != nil {
		t.Fatal(err)
	}
	guest := f.h.newSession(t)
	// The right prefix and a secret of the right shape, one character off:
	// only the digest can tell it apart.
	last := code[len(code)-1]
	swap := byte('a')
	if last == 'a' {
		swap = 'b'
	}
	forged := code[:len(code)-1] + string(swap)
	if _, err := store.AlbumLinkScheme.Parse(forged); err != nil {
		t.Fatal("fixture: the forged code is not well formed")
	}
	other := token.NewPrefixed("tds")
	var bodies []string
	for _, bad := range []string{
		forged, "x", "shr_", "shr__", "shr_" + key.Prefix + "_", "shr_" + key.Prefix + "_wrongsecretwrongsecretwrongsecret",
		strings.Replace(code, "shr_", "imv_", 1), strings.Replace(code, "shr_", "tds_", 1), other.Full, code + "x",
		strings.Repeat("a", 4096), strings.Repeat(code, 100), "shr_'%20OR%201=1--_x", "%2e%2e", strings.ToUpper(code),
		"%E2%80%AE" + code, code[:len(code)-1] + "%00",
	} {
		response, body := guest.get("/s/" + bad + "/")
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("%q answered %d", bad, response.StatusCode)
		}
		if strings.HasPrefix(bad, "shr_") || strings.HasPrefix(bad, "imv_") || strings.HasPrefix(bad, "tds_") {
			assertGuestHeaders(t, response, bad)
			bodies = append(bodies, body)
		}
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Fatal("bad codes are distinguishable", b, bodies[0])
		}
	}
	// The real code still works after all that.
	if response, _ := guest.get("/s/" + code + "/"); response.StatusCode != http.StatusOK {
		t.Fatal("the real link stopped working", response.StatusCode)
	}
}

// A link stops at its expiry to the second: it works one second before and
// not at the instant itself.
func TestShareLinkExpiresToTheSecond(t *testing.T) {
	f := newShareFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{})
	guest := f.h.newSession(t)
	now := time.Now().Unix()
	if _, err := f.h.store.DB().ExecContext(t.Context(), `UPDATE album_links SET created_at = ?, expires_at = ?`, now-100, now+30); err != nil {
		t.Fatal(err)
	}
	if response, _ := guest.get("/s/" + code + "/"); response.StatusCode != http.StatusOK {
		t.Fatal("a link that has 30 seconds left does not work", response.StatusCode)
	}
	if _, err := f.h.store.DB().ExecContext(t.Context(), `UPDATE album_links SET expires_at = ?`, time.Now().Unix()-1); err != nil {
		t.Fatal(err)
	}
	if response, _ := guest.get("/s/" + code + "/"); response.StatusCode != http.StatusNotFound {
		t.Fatal("a link expired by one second still works", response.StatusCode)
	}
}

func TestShareLinksAreCappedPerAlbum(t *testing.T) {
	f := newShareFixture(t)
	for range store.MaxWorkingAlbumLinks {
		f.makeLink(t, f.ownerS, url.Values{})
	}
	response, body := f.ownerS.post("/a/"+f.album.Slug+"/links", url.Values{})
	if response.StatusCode != http.StatusConflict || !strings.Contains(body, "already has 10 working links. Revoke one") {
		t.Fatal("the cap was not enforced", response.StatusCode)
	}
	links := f.links(t)
	if response, _ := f.ownerS.post(fmt.Sprintf("/a/%s/links/%d/revoke", f.album.Slug, links[0].ID), url.Values{}); response.StatusCode != http.StatusOK {
		t.Fatal("revoke", response.StatusCode)
	}
	f.makeLink(t, f.ownerS, url.Values{})
	// The cap is per album: another album of the same owner starts at none.
	other, err := f.h.store.CreateAlbum(t.Context(), f.owner.ID, store.AlbumInput{Title: "Second", Visibility: models.VisibilityMembers})
	if err != nil {
		t.Fatal(err)
	}
	if response, _ := f.ownerS.post("/a/"+other.Slug+"/links", url.Values{}); response.StatusCode != http.StatusOK {
		t.Fatal("the cap spilled into another album", response.StatusCode)
	}
}

// Concurrent creates, through comfylib and through the page, never leave an
// album with more than ten working links.
func TestShareLinkCapHoldsUnderConcurrency(t *testing.T) {
	f := newShareFixture(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	made, refused := 0, 0
	for i := range 3 * store.MaxWorkingAlbumLinks {
		wg.Go(func() {
			_, err := f.h.srv.shareLinks.Create(t.Context(), sharelink.Request{Member: f.owner.ID, Item: store.AlbumLinkItem(f.album.ID),
				Lifetime: sharelink.DefaultLifetime(), Note: fmt.Sprint(i)})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				made++
			case errors.Is(err, sharelink.ErrItemLimit):
				refused++
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if made != store.MaxWorkingAlbumLinks || refused != 2*store.MaxWorkingAlbumLinks || len(f.links(t)) != store.MaxWorkingAlbumLinks {
		t.Fatal("concurrent creation passed the cap", made, refused, len(f.links(t)))
	}

	g := newShareFixture(t)
	statuses := make(chan int, 2*store.MaxWorkingAlbumLinks)
	for range 2 * store.MaxWorkingAlbumLinks {
		wg.Go(func() {
			response, _ := g.ownerS.post("/a/"+g.album.Slug+"/links", url.Values{})
			statuses <- response.StatusCode
		})
	}
	wg.Wait()
	close(statuses)
	ok := 0
	for status := range statuses {
		switch status {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
		default:
			t.Error("concurrent page create answered", status)
		}
	}
	if ok != store.MaxWorkingAlbumLinks || len(g.links(t)) != store.MaxWorkingAlbumLinks {
		t.Fatal("concurrent page creates passed the cap", ok, len(g.links(t)))
	}
}

func TestShareLinkSchemaRefusesBadRows(t *testing.T) {
	f := newShareFixture(t)
	db := f.h.store.DB()
	now := time.Now().Unix()
	for name, stmt := range map[string][]any{
		"expiry before creation": {`INSERT INTO album_links (album_id, created_by, prefix, code_hash, created_at, expires_at) VALUES (?, ?, 'p1', 'h', ?, ?)`, f.album.ID, f.owner.ID, now, now},
		"unknown album":          {`INSERT INTO album_links (album_id, created_by, prefix, code_hash, created_at, expires_at) VALUES (?, ?, 'p2', 'h', ?, ?)`, 999999, f.owner.ID, now, now + 60},
		"no expiry":              {`INSERT INTO album_links (album_id, created_by, prefix, code_hash, created_at) VALUES (?, ?, 'p3', 'h', ?)`, f.album.ID, f.owner.ID, now},
		"download not a flag":    {`INSERT INTO album_links (album_id, created_by, prefix, code_hash, created_at, expires_at, allow_download) VALUES (?, ?, 'p4', 'h', ?, ?, 2)`, f.album.ID, f.owner.ID, now, now + 60},
	} {
		if _, err := db.ExecContext(t.Context(), stmt[0].(string), stmt[1:]...); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	created := time.Now().UTC().Truncate(time.Second)
	minted := store.AlbumLinkScheme.New()
	link := sharelink.Link{Item: store.AlbumLinkItem(f.album.ID), Member: f.owner.ID, Key: minted.Key, Created: created,
		Expires: created.AddDate(0, 0, sharelink.MaxLifetimeDays).Add(time.Hour)}
	if _, err := f.h.store.AlbumLinks().Create(t.Context(), link, store.AlbumLinkLimits(link.Item)); err == nil {
		t.Fatal("the store accepted a lifetime past the maximum")
	}
	link.Expires = created.Add(-time.Hour)
	if _, err := f.h.store.AlbumLinks().Create(t.Context(), link, store.AlbumLinkLimits(link.Item)); err == nil {
		t.Fatal("the store accepted a link that is already expired")
	}
	f.makeLink(t, f.ownerS, url.Values{})
	var stored int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM album_links WHERE code_hash LIKE 'shr_%' OR length(code_hash) <> 64`).Scan(&stored); err != nil || stored != 0 {
		t.Fatal("a code was stored in the clear", stored, err)
	}
}

// A link Imvault 0.32.0 handed out, stored exactly as 0.32.0 stored it,
// opens the album, its files and its summary through the new code.
func TestShareLinkFrom0320KeepsWorking(t *testing.T) {
	f := newShareFixture(t)
	old := token.NewPrefixed("shr")
	now := time.Now().Unix()
	if _, err := f.h.store.DB().ExecContext(t.Context(), `INSERT INTO album_links
		(album_id, created_by, prefix, code_hash, label, created_at, expires_at) VALUES (?, ?, ?, ?, 'old', ?, ?)`,
		f.album.ID, f.owner.ID, old.Prefix, token.Hash(old.Full), now-86400, now+6*86400); err != nil {
		t.Fatal(err)
	}
	guest := f.h.newSession(t)
	for _, path := range []string{"/s/" + old.Full + "/", "/s/" + old.Full + "/summary", "/s/" + old.Full + "/slideshow",
		"/s/" + old.Full + "/f/" + f.ids["owner-members"] + "/thumb"} {
		if response, _ := guest.get(path); response.StatusCode != http.StatusOK {
			t.Errorf("%s answered %d", path, response.StatusCode)
		}
	}
	if response, _ := guest.get("/s/" + old.Full + "/download"); response.StatusCode != http.StatusForbidden {
		t.Fatal("a 0.32.0 view-only link allows the download", response.StatusCode)
	}
	if _, page := f.ownerS.get("/a/" + f.album.Slug); !strings.Contains(page, "Share by link (1 working)") || !strings.Contains(page, ">old<") {
		t.Fatal("the 0.32.0 link is not listed", page)
	}
	links := f.links(t)
	if response, _ := f.ownerS.post(fmt.Sprintf("/a/%s/links/%d/revoke", f.album.Slug, links[0].ID), url.Values{}); response.StatusCode != http.StatusOK {
		t.Fatal("revoking a 0.32.0 link", response.StatusCode)
	}
	if response, _ := guest.get("/s/" + old.Full + "/"); response.StatusCode != http.StatusNotFound {
		t.Fatal("a revoked 0.32.0 link still works", response.StatusCode)
	}
}

// The lifetime field is "lifetime" now. A form left open from 0.32.0 posts
// "days", which still sets the lifetime for one release; "lifetime" wins
// when both are sent.
func TestShareLinkFormReadsLifetimeAndTheOldDaysField(t *testing.T) {
	f := newShareFixture(t)
	_, page := f.ownerS.get("/a/" + f.album.Slug)
	if !strings.Contains(page, `<select name="lifetime">`) || strings.Contains(page, `name="days"`) {
		t.Fatal("the form does not post lifetime", page)
	}
	for _, label := range []string{"1 day", "1 week", "1 month", "3 months", "1 year"} {
		if !strings.Contains(page, ">"+label+"</option>") {
			t.Errorf("the form does not offer %s", label)
		}
	}
	for _, c := range []struct {
		form url.Values
		days int
	}{
		{url.Values{"lifetime": {"1"}}, 1},
		{url.Values{"lifetime": {"365"}}, 365},
		{url.Values{"days": {"30"}}, 30},
		{url.Values{"days": {"90"}, "lifetime": {"1"}}, 1},
		{url.Values{}, 7},
		{url.Values{"lifetime": {""}}, 7},
	} {
		f.makeLink(t, f.ownerS, c.form)
		link := f.links(t)[0]
		if got := link.Expires.Sub(link.Created); got != time.Duration(c.days)*24*time.Hour {
			t.Errorf("%v: the link works for %v, want %d days", c.form, got, c.days)
		}
	}
	// A form that comes back with an error keeps the chosen lifetime.
	_, body := f.ownerS.post("/a/"+f.album.Slug+"/links", url.Values{"lifetime": {"90"}, "label": {strings.Repeat("x", 81)}})
	if !strings.Contains(body, `<option value="90" selected>`) {
		t.Fatal("the lifetime was lost on an error", body)
	}
}

// The copy panel shows the new link once, as an absolute address in a
// read-only field the copy button works on.
func TestShareLinkCopyPanel(t *testing.T) {
	f := newShareFixture(t)
	response, body := f.ownerS.post("/a/"+f.album.Slug+"/links", url.Values{})
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "Copy this link now") ||
		!regexp.MustCompile(`<input id="comfy-share-copy-url" type="text" readonly data-comfy-copy value="http://[^"]+/s/shr_[a-z0-9]+_[a-z0-9]+"`).MatchString(body) {
		t.Fatal("the copy panel is missing or malformed", response.StatusCode, body)
	}
	if _, page := f.ownerS.get("/a/" + f.album.Slug); strings.Contains(page, "Copy this link now") {
		t.Fatal("the copy panel is shown again")
	}
}

// Revoking through an album reaches only that album's links, and a member
// cannot revoke another member's link through their own album.
func TestShareLinkRevokeStaysWithinItsAlbum(t *testing.T) {
	f := newShareFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{})
	link := f.links(t)[0]
	contributor := f.h.sessionFor(t, f.contributor.ID)
	own, err := f.h.store.CreateAlbum(t.Context(), f.contributor.ID, store.AlbumInput{Title: "Mine", Visibility: models.VisibilityMembers})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{fmt.Sprint(link.ID), "0", "-1", "abc", "99999999999999999999", fmt.Sprint(link.ID + 1000)} {
		if response, _ := contributor.post("/a/"+own.Slug+"/links/"+id+"/revoke", url.Values{}); response.StatusCode != http.StatusNotFound {
			t.Errorf("revoke %s through another album: %d", id, response.StatusCode)
		}
	}
	if response, _ := f.h.newSession(t).get("/s/" + code + "/"); response.StatusCode != http.StatusOK {
		t.Fatal("another member revoked the link", response.StatusCode)
	}
	// Revoking twice keeps the first time.
	if response, _ := f.ownerS.post(fmt.Sprintf("/a/%s/links/%d/revoke", f.album.Slug, link.ID), url.Values{}); response.StatusCode != http.StatusOK {
		t.Fatal("revoke", response.StatusCode)
	}
	first := f.links(t)[0].Revoked
	if _, err := f.h.store.DB().ExecContext(t.Context(), `UPDATE album_links SET revoked_at = revoked_at - 100`); err != nil {
		t.Fatal(err)
	}
	first = first.Add(-100 * time.Second)
	if response, _ := f.ownerS.post(fmt.Sprintf("/a/%s/links/%d/revoke", f.album.Slug, link.ID), url.Values{}); response.StatusCode != http.StatusOK {
		t.Fatal("revoke again", response.StatusCode)
	}
	if got := f.links(t)[0].Revoked; !got.Equal(first) {
		t.Fatal("a second revoke moved the time", got, first)
	}
}

// Suspending a member stops their links for good: they stay revoked when
// the account is enabled again.
func TestSuspendingAMemberRevokesTheirLinks(t *testing.T) {
	f := newShareFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{})
	admin := f.h.provisionAdmin("suspender")
	adminS := f.h.sessionFor(t, admin.ID)
	if response, _ := adminS.post(fmt.Sprintf("/admin/users/%d/disabled", f.owner.ID), url.Values{"disabled": {"1"}}); response.StatusCode >= 400 {
		t.Fatal("suspend", response.StatusCode)
	}
	if f.links(t)[0].Revoked.IsZero() {
		t.Fatal("suspending the member did not revoke the link")
	}
	if err := f.h.store.SetUserDisabled(t.Context(), f.owner.ID, false); err != nil {
		t.Fatal(err)
	}
	if response, _ := f.h.newSession(t).get("/s/" + code + "/"); response.StatusCode != http.StatusNotFound {
		t.Fatal("the link came back with the account", response.StatusCode)
	}
}

// readAlbumLinkForm accepts exactly the five lifetimes and returns a note
// that is one line, free of invisible characters, and at most 80 characters.
func TestAlbumLinkFormProperties(t *testing.T) {
	valid := map[int]bool{1: true, 7: true, 30: true, 90: true, 365: true}
	read := func(values url.Values) (albumLinkForm, string) {
		r := httptest.NewRequest(http.MethodPost, "/a/x/links", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return readAlbumLinkForm(r)
	}
	lifetimes := func(n int16) bool {
		form, problem := read(url.Values{"lifetime": {strconv.Itoa(int(n))}})
		if valid[int(n)] {
			return problem == "" && form.Lifetime.Days == int(n)
		}
		return problem != ""
	}
	if err := quick.Check(lifetimes, &quick.Config{MaxCount: 5000}); err != nil {
		t.Fatal(err)
	}
	notes := func(label string) bool {
		form, problem := read(url.Values{"label": {label}})
		if problem != "" {
			return true
		}
		return utf8.RuneCountInString(form.Label) <= store.MaxAlbumLinkLabel && utf8.ValidString(form.Label) &&
			!strings.ContainsFunc(form.Label, func(r rune) bool {
				return unicode.IsControl(r) || (r >= '‪' && r <= '\u202e') || (r >= '\u2066' && r <= '⁩') || r == '\n'
			})
	}
	if err := quick.Check(notes, &quick.Config{MaxCount: 5000}); err != nil {
		t.Fatal(err)
	}
}

func FuzzAlbumLinkForm(f *testing.F) {
	for _, seed := range [][2]string{{"7", "for Grandma"}, {"", ""}, {"14", "\u202eevil"}, {"0365", strings.Repeat("é", 81)}, {"1\x00", "a\nb"}} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, lifetime, label string) {
		r := httptest.NewRequest(http.MethodPost, "/a/x/links", strings.NewReader(url.Values{"lifetime": {lifetime}, "label": {label}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		form, problem := readAlbumLinkForm(r)
		if problem != "" {
			return
		}
		if _, err := sharelink.ParseLifetime(lifetime); err != nil {
			t.Fatalf("accepted lifetime %q", lifetime)
		}
		if utf8.RuneCountInString(form.Label) > store.MaxAlbumLinkLabel || strings.ContainsAny(form.Label, "\n\r\x00\u202e") {
			t.Fatalf("accepted note %q", form.Label)
		}
	})
}

func TestShareLinkTerminalPreview(t *testing.T) {
	f := newShareFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{"label": {"Private label"}})
	client := f.h.client
	read := func(method, suffix string, status int) string {
		r, err := http.NewRequestWithContext(t.Context(), method, f.h.server.URL+"/s/"+code+suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Accept", "text/plain")
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer mustClose(t, resp.Body)
		assertGuestHeaders(t, resp, "album text")
		if resp.StatusCode != status || resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" || resp.Header.Get("Set-Cookie") != "" || resp.Request.URL.Path != r.URL.Path {
			t.Fatal("unexpected preview", resp.StatusCode)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	body := read("GET", "", 200)
	if !strings.Contains(body, "3 files") || !strings.Contains(body, f.album.Title) || !strings.Contains(body, "Expires") || body != read("GET", "/", 200) || read("HEAD", "", 200) != "" {
		t.Fatal("wrong file count or preview", body)
	}
	client = f.ownerS.client
	if body != read("GET", "", 200) {
		t.Fatal("owner received a personalized guest view")
	}
	for _, private := range []string{code, "Private label", f.ids["guest-private"], f.ids["owner-private"], "share-contributor", "<img"} {
		if strings.Contains(body, private) {
			t.Fatal("unexpected secret, file ID or markup")
		}
	}
	if response, _ := f.ownerS.post(fmt.Sprintf("/a/%s/links/%d/revoke", f.album.Slug, f.links(t)[0].ID), url.Values{}); response.StatusCode != 200 {
		t.Fatal(response.StatusCode)
	}
	if body := read("GET", "", 404); !strings.Contains(body, sharelink.UnavailableTitle) || strings.Contains(body, f.album.Title) {
		t.Fatal("revoked preview still available")
	}
}

func TestGuestLogPrivacy(t *testing.T) {
	var out strings.Builder
	s := &Server{log: slog.New(slog.NewTextHandler(&out, nil))}
	for _, path := range []string{"/s/private-code/f/item/raw", "/s/private-code", "/reset/private-code", "/verify/private-code", "/join/private-code", "/other/../s/private-code"} {
		out.Reset()
		r := httptest.NewRequest("POST", path, nil)
		s.logMW(http.NotFoundHandler()).ServeHTTP(httptest.NewRecorder(), r)
		if anonymousRead(r) || strings.Contains(out.String(), "private-code") || !strings.Contains(out.String(), "[redacted]") {
			t.Fatal("request exposed an access code or skipped CSRF")
		}
	}
	if requestLogPath(httptest.NewRequest("GET", "/albums", nil)) != "/albums" {
		t.Fatal("lost ordinary log paths")
	}
}

func TestOlderWorkingAlbumLink(t *testing.T) {
	f := newShareFixture(t)
	f.makeLink(t, f.ownerS, url.Values{})
	old := f.links(t)[0]
	links := f.h.store.AlbumLinks()
	for range albumLinkHistory {
		recent := old
		recent.ID = 0
		recent.Key = store.AlbumLinkScheme.New().Key
		created, err := links.Create(t.Context(), recent, sharelink.DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := links.Revoke(t.Context(), created.ID, created.Member, created.Created); err != nil || !ok {
			t.Fatal(err)
		}
	}
	response, page := f.ownerS.get("/a/" + f.album.Slug)
	if response.StatusCode != 200 || !strings.Contains(page, "Share by link (1 working)") || !strings.Contains(page, fmt.Sprintf("/links/%d/revoke", old.ID)) {
		t.Fatal("history hid the working link", response.StatusCode)
	}
}
