// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"imvault/internal/models"
	"imvault/internal/sharelinks"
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

func assertGuestHeaders(t *testing.T, response *http.Response, path string) {
	t.Helper()
	if !strings.Contains(response.Header.Get("Cache-Control"), "no-store") ||
		response.Header.Get("Referrer-Policy") != "no-referrer" ||
		!strings.Contains(response.Header.Get("X-Robots-Tag"), "noindex") {
		t.Fatalf("%s lacks guest headers: %v", path, response.Header)
	}
}

func TestShareLinkShowsOnlyWhatItsCreatorMayShare(t *testing.T) {
	f := newShareFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{"label": {"for <i>Grandma</i>"}, "days": {"30"}})

	_, page := f.ownerS.get("/a/" + f.album.Slug)
	if !strings.Contains(page, "for &lt;i&gt;Grandma&lt;/i&gt;") || !strings.Contains(page, "Share by link (1 working)") {
		t.Fatal("owner's panel does not list the escaped label and working count", page)
	}
	if strings.Contains(page, code) {
		t.Fatal("the full code is shown again after it was made")
	}

	guest := f.h.newSession(t)
	response, body := guest.get("/s/" + code)
	if response.StatusCode != http.StatusOK {
		t.Fatal("guest could not open the link", response.StatusCode, body)
	}
	assertGuestHeaders(t, response, "/s/code")
	if !strings.Contains(body, "Family &lt;b&gt;reunion&lt;/b&gt;") || !strings.Contains(body, "This link works until") {
		t.Fatal("guest page lacks the escaped title or the deadline", body)
	}
	for _, shown := range []string{"owner-private", "owner-members", "guest-public"} {
		if !strings.Contains(body, "/s/"+code+"/f/"+f.ids[shown]+"/thumb") {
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
	code := f.makeLink(t, f.ownerS, url.Values{"days": {"7"}})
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
			links, err := f.h.store.AlbumLinks(t.Context(), f.album.ID)
			if err != nil || len(links) != 1 {
				t.Fatal(links, err)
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
			if response, _ := guest.get("/s/" + code); response.StatusCode != http.StatusOK {
				t.Fatal("link did not work to begin with", response.StatusCode)
			}
			c.action(t, f, code)
			for _, path := range append(paths(code), "/s/"+code+"/f/"+f.ids["owner-private"]+"/thumb") {
				response, body := guest.get(path)
				if response.StatusCode != http.StatusNotFound {
					t.Errorf("%s still answers %d after %s", path, response.StatusCode, c.name)
				}
				if strings.HasSuffix(path, code) && !strings.Contains(body, "This link doesn") {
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
	_, body := guest.get("/s/" + code)
	// An administrator's link shows the administrator's own files and public
	// ones: none of the owner's private photos.
	if strings.Contains(body, f.ids["owner-private"]) || !strings.Contains(body, f.ids["guest-public"]) {
		t.Fatal("an administrator's link showed the wrong files", body)
	}
	f.h.provisionAdmin("share-admin-two") // the last administrator cannot be demoted
	if err := f.h.store.SetUserRole(t.Context(), admin.ID, models.RoleMember); err != nil {
		t.Fatal(err)
	}
	if response, _ := guest.get("/s/" + code); response.StatusCode != http.StatusNotFound {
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
	links, err := f.h.store.AlbumLinks(t.Context(), f.album.ID)
	if err != nil {
		t.Fatal(err)
	}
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
	if response, _ := f.h.newSession(t).get("/s/" + code); response.StatusCode != http.StatusOK {
		t.Fatal("the link stopped working after refused revocations")
	}
	// A missing CSRF token is refused before anything is made.
	request, err := http.NewRequest(http.MethodPost, f.h.server.URL+"/a/"+f.album.Slug+"/links", strings.NewReader("days=7"))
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
	if links, _ := f.h.store.AlbumLinks(t.Context(), f.album.ID); len(links) != 1 {
		t.Fatal("refused requests made links", len(links))
	}
}

func TestShareLinkRejectsAdversarialInput(t *testing.T) {
	f := newShareFixture(t)
	for _, form := range []url.Values{
		{"days": {"-1"}}, {"days": {"366"}}, {"days": {"100000000000"}}, {"days": {"abc"}}, {"days": {"0.5"}}, {"days": {"7 "}, "label": {strings.Repeat("x", 81)}},
		{"days": {"7"}, "label": {strings.Repeat("é", 81)}},
	} {
		response, body := f.ownerS.post("/a/"+f.album.Slug+"/links", form)
		if response.StatusCode != http.StatusUnprocessableEntity || shareCodePattern.MatchString(body) {
			t.Errorf("%v: %d", form, response.StatusCode)
		}
	}
	if links, _ := f.h.store.AlbumLinks(t.Context(), f.album.ID); len(links) != 0 {
		t.Fatal("invalid forms made links", len(links))
	}
	code := f.makeLink(t, f.ownerS, url.Values{"label": {strings.Repeat("é", 80)}})
	prefix, _ := sharelinks.Split(code)
	guest := f.h.newSession(t)
	// The right prefix and a secret of the right shape, one character off:
	// only the digest can tell it apart.
	last := code[len(code)-1]
	swap := byte('a')
	if last == 'a' {
		swap = 'b'
	}
	forged := code[:len(code)-1] + string(swap)
	if _, ok := sharelinks.Split(forged); !ok {
		t.Fatal("fixture: the forged code is not well formed")
	}
	var messages []string
	for _, bad := range []string{
		forged, "x", "shr_", "shr__", "shr_" + prefix + "_", "shr_" + prefix + "_wrongsecretwrongsecretwrongsecret",
		strings.Replace(code, "shr_", "imv_", 1), code + "x", strings.Repeat("a", 4096), "shr_'%20OR%201=1--_x", "%2e%2e",
	} {
		response, body := guest.get("/s/" + bad)
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("%q answered %d", bad, response.StatusCode)
		}
		if i := strings.Index(body, "This link doesn"); i >= 0 {
			messages = append(messages, body[i:i+40])
		}
	}
	for _, m := range messages[1:] {
		if m != messages[0] {
			t.Fatal("bad codes are distinguishable", messages)
		}
	}
}

func TestShareLinksAreCappedPerAlbum(t *testing.T) {
	f := newShareFixture(t)
	for range sharelinks.MaxActivePerAlbum {
		f.makeLink(t, f.ownerS, url.Values{})
	}
	response, body := f.ownerS.post("/a/"+f.album.Slug+"/links", url.Values{})
	if response.StatusCode != http.StatusConflict || !strings.Contains(body, "Revoke one") {
		t.Fatal("the cap was not enforced", response.StatusCode)
	}
	links, _ := f.h.store.AlbumLinks(t.Context(), f.album.ID)
	if response, _ := f.ownerS.post(fmt.Sprintf("/a/%s/links/%d/revoke", f.album.Slug, links[0].ID), url.Values{}); response.StatusCode != http.StatusOK {
		t.Fatal("revoke", response.StatusCode)
	}
	f.makeLink(t, f.ownerS, url.Values{})
}

func TestShareLinkCapHoldsUnderConcurrency(t *testing.T) {
	f := newShareFixture(t)
	var wg sync.WaitGroup
	for i := range 3 * sharelinks.MaxActivePerAlbum {
		wg.Go(func() {
			generated := sharelinks.Generate()
			_, err := f.h.store.CreateAlbumLink(t.Context(), f.album.ID, f.owner.ID, fmt.Sprint(i), generated.Prefix, generated.Hash, time.Now().Add(time.Hour), false)
			if err != nil && err != store.ErrTooManyLinks {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	links, err := f.h.store.AlbumLinks(t.Context(), f.album.ID)
	if err != nil || len(links) != sharelinks.MaxActivePerAlbum {
		t.Fatal("concurrent creation passed the cap", len(links), err)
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
	} {
		if _, err := db.ExecContext(t.Context(), stmt[0].(string), stmt[1:]...); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	generated := sharelinks.Generate()
	if _, err := f.h.store.CreateAlbumLink(t.Context(), f.album.ID, f.owner.ID, "", generated.Prefix, generated.Hash, time.Now().Add(sharelinks.MaxLifetime+time.Hour), false); err == nil {
		t.Fatal("the store accepted a lifetime past the maximum")
	}
	if _, err := f.h.store.CreateAlbumLink(t.Context(), f.album.ID, f.owner.ID, "", generated.Prefix, generated.Hash, time.Now().Add(-time.Hour), false); err == nil {
		t.Fatal("the store accepted a link that is already expired")
	}
	var stored int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM album_links WHERE code_hash LIKE 'shr_%'`).Scan(&stored); err != nil || stored != 0 {
		t.Fatal("a code was stored in the clear", stored, err)
	}
}

func TestShareLinkLifetimesAndCodes(t *testing.T) {
	for days := -400; days <= 400; days++ {
		lifetime, ok := sharelinks.Lifetime(days)
		switch {
		case days == 0:
			if !ok || lifetime != sharelinks.DefaultLifetime {
				t.Fatal("blank lifetime", lifetime, ok)
			}
		case days < 1 || days > 365:
			if ok {
				t.Fatal("accepted", days)
			}
		default:
			if !ok || lifetime != time.Duration(days)*24*time.Hour || lifetime > sharelinks.MaxLifetime {
				t.Fatal("refused or wrong", days, lifetime)
			}
		}
	}
	for _, days := range sharelinks.Choices() {
		if _, ok := sharelinks.Lifetime(days); !ok {
			t.Fatal("a choice offered in the form is refused", days)
		}
	}
	seen := map[string]bool{}
	for range 200 {
		g := sharelinks.Generate()
		prefix, ok := sharelinks.Split(g.Full)
		if !ok || prefix != g.Prefix || !sharelinks.Verify(g.Full, g.Hash) || seen[g.Full] {
			t.Fatal("code round trip", g.Full)
		}
		seen[g.Full] = true
		tampered := g.Full[:len(g.Full)-1] + string("ab"[len(g.Full)%2])
		if tampered != g.Full && sharelinks.Verify(tampered, g.Hash) {
			t.Fatal("a tampered code verified")
		}
	}
}
