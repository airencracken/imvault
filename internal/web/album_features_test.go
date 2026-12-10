// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"imvault/internal/models"
	"imvault/internal/sharelinks"
	"imvault/internal/store"
)

var (
	slideSrcPattern   = regexp.MustCompile(`<img class="slideshow-media" src="([^"]+)"`)
	slidePlacePattern = regexp.MustCompile(`</span>\s*(\d+) of (\d+)</p>`)
	slideFileID       = regexp.MustCompile(`/f/([^/]+)/`)
)

// walkSlideshow visits every slide at base and returns the file each one
// shows, in order, with the image addresses.
func walkSlideshow(t *testing.T, s *session, base string) (ids, srcs []string) {
	t.Helper()
	response, body := s.get(base + "?n=1")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("%s: %d", base, response.StatusCode)
	}
	place := slidePlacePattern.FindStringSubmatch(body)
	if place == nil {
		if strings.Contains(body, "nothing in this album to show") {
			return nil, nil
		}
		t.Fatal("slideshow has no position", body)
	}
	total, _ := strconv.Atoi(place[2])
	for n := 1; n <= total; n++ {
		_, body := s.get(fmt.Sprintf("%s?n=%d", base, n))
		match := slideSrcPattern.FindStringSubmatch(body)
		if match == nil {
			t.Fatalf("slide %d has no image: %s", n, body)
		}
		src := strings.ReplaceAll(match[1], "&amp;", "&")
		srcs = append(srcs, src)
		ids = append(ids, slideFileID.FindStringSubmatch(src)[1])
	}
	return ids, srcs
}

func idsOf(f shareFixture, names ...string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, f.ids[name])
	}
	slices.Sort(out)
	return out
}

func sorted(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

func TestAlbumSlideshowShowsWhatEachViewerMaySeeInAlbumOrder(t *testing.T) {
	f := newShareFixture(t)
	viewer := f.h.seedUser("slideshow-viewer")
	base := "/a/" + f.album.Slug + "/slideshow"
	for _, c := range []struct {
		name string
		user *models.User
		want []string
	}{
		{"owner", f.owner, idsOf(f, "owner-private", "owner-members", "guest-members", "guest-public")},
		{"contributor", f.contributor, idsOf(f, "owner-members", "guest-members", "guest-private", "guest-public")},
		{"member", viewer, idsOf(f, "owner-members", "guest-members", "guest-public")},
	} {
		s := f.h.sessionFor(t, c.user.ID)
		ids, srcs := walkSlideshow(t, s, base)
		if !slices.Equal(sorted(ids), c.want) {
			t.Errorf("%s saw %v, want %v", c.name, sorted(ids), c.want)
		}
		files, err := f.h.store.ListFiles(t.Context(), albumFilesForViewer(f.album.ID, c.user))
		if err != nil {
			t.Fatal(err)
		}
		order := make([]string, 0, len(files))
		for _, file := range files {
			order = append(order, file.ID)
		}
		if !slices.Equal(ids, order) {
			t.Errorf("%s: slides %v are not in the album page's order %v", c.name, ids, order)
		}
		for _, src := range srcs {
			if response, _ := s.getBytes(src); response.StatusCode != http.StatusOK {
				t.Errorf("%s: slide image %s: %d", c.name, src, response.StatusCode)
			}
		}
	}
	// A members' album is not shown to somebody signed out, slideshow or not.
	if response, _ := f.h.newSession(t).get(base); response.StatusCode != http.StatusNotFound {
		t.Fatal("signed-out visitor opened a members' slideshow", response.StatusCode)
	}
	if response, _ := f.h.sessionFor(t, viewer.ID).get("/a/no-such-album/slideshow"); response.StatusCode != http.StatusNotFound {
		t.Fatal("missing album", response.StatusCode)
	}
}

func TestSharedSlideshowUsesTheLinkAndStripsMetadata(t *testing.T) {
	f := newShareFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{"days": {"7"}})
	guest := f.h.newSession(t)
	response, page := guest.get("/s/" + code + "/slideshow")
	if response.StatusCode != http.StatusOK {
		t.Fatal("guest slideshow", response.StatusCode)
	}
	assertGuestHeaders(t, response, "slideshow")
	if strings.Contains(page, `"/f/`) || strings.Contains(page, `"/a/`) {
		t.Fatal("the guest slideshow points at signed-in routes", page)
	}
	ids, srcs := walkSlideshow(t, guest, "/s/"+code+"/slideshow")
	if want := idsOf(f, "owner-private", "owner-members", "guest-public"); !slices.Equal(sorted(ids), want) {
		t.Fatalf("guest saw %v, want %v", sorted(ids), want)
	}
	for _, src := range srcs {
		if !strings.HasPrefix(src, "/s/"+code+"/f/") {
			t.Errorf("slide %s is not served through the link", src)
		}
		response, data := guest.getBytes(src)
		if response.StatusCode != http.StatusOK || bytes.Contains(data, []byte(gpsMarker)) {
			t.Errorf("slide %s: %d, location present: %v", src, response.StatusCode, bytes.Contains(data, []byte(gpsMarker)))
		}
	}
	// Guests see a label, never the uploader's file name.
	for n := 1; n <= len(ids); n++ {
		_, body := guest.get(fmt.Sprintf("/s/%s/slideshow?n=%d", code, n))
		for name := range f.ids {
			if strings.Contains(body, name+".jpg") {
				t.Errorf("slide %d shows the file name %s.jpg", n, name)
			}
		}
	}
	if response, _ := guest.get("/s/shr_bad_code/slideshow"); response.StatusCode != http.StatusNotFound {
		t.Fatal("a bad code opened a slideshow", response.StatusCode)
	}
}

func TestSlideshowWorksWithoutJavaScriptAndUnderTheCSP(t *testing.T) {
	f := newShareFixture(t)
	base := "/a/" + f.album.Slug + "/slideshow"
	response, playing := f.ownerS.get(base + "?play=1&every=10")
	if response.StatusCode != http.StatusOK {
		t.Fatal(response.StatusCode)
	}
	if csp := response.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Fatal("slideshow is served without the CSP", csp)
	}
	refresh := regexp.MustCompile(`<noscript><meta http-equiv="refresh" content="10;url=([^"]+)"></noscript>`).FindStringSubmatch(playing)
	if refresh == nil {
		t.Fatal("a playing slideshow has no refresh for browsers without JavaScript", playing)
	}
	next, err := url.Parse(strings.ReplaceAll(refresh[1], "&amp;", "&"))
	if err != nil || next.Path != base || next.Query().Get("n") != "2" || next.Query().Get("play") != "1" || next.Query().Get("every") != "10" {
		t.Fatal("the refresh does not lead to the next slide, still playing", refresh[1])
	}
	if !strings.Contains(playing, ">Pause</a>") || strings.Contains(playing, ">Play</a>") {
		t.Fatal("a playing slideshow offers the wrong control")
	}
	_, paused := f.ownerS.get(base + "?n=2&every=10")
	if strings.Contains(paused, "http-equiv") || !strings.Contains(paused, ">Play</a>") {
		t.Fatal("a paused slideshow still moves on, or has no Play")
	}
	for _, page := range []string{playing, paused} {
		for _, tag := range regexp.MustCompile(`<script[^>]*>`).FindAllString(page, -1) {
			if !strings.Contains(tag, `src="/static/`) {
				t.Errorf("inline script would be blocked by the CSP: %s", tag)
			}
		}
		if regexp.MustCompile(`\son[a-z]+=`).MatchString(page) {
			t.Error("an inline event handler would be blocked by the CSP")
		}
		if !strings.Contains(page, `<script src="/static/js/slideshow.js" defer></script>`) {
			t.Error("the slideshow script is not loaded")
		}
	}
	if response, data := f.ownerS.getBytes("/static/js/slideshow.js"); response.StatusCode != http.StatusOK || !bytes.Contains(data, []byte("data-slideshow")) {
		t.Fatal("slideshow.js is not served", response.StatusCode)
	}
	// The single slide of a one-file album does not refresh onto itself.
	h, owner, album := setupAlbumPage(t)
	seedAlbumPageFile(t, h, owner.ID, "only", time.Now(), models.VisibilityPublic, nil, album)
	if _, body := h.sessionFor(t, owner.ID).get("/a/" + album.Slug + "/slideshow?play=1"); strings.Contains(body, "http-equiv") {
		t.Fatal("a one-slide slideshow refreshes onto itself")
	}
}

func TestSlideshowCopesWithAdversarialAddresses(t *testing.T) {
	f := newShareFixture(t)
	base := "/a/" + f.album.Slug + "/slideshow"
	for query, wantPosition := range map[string]string{
		"n=-5": "1", "n=0": "1", "n=abc": "1", "n=99999999999999999999": "1", "n=4000": "4", "n=2&n=3": "2",
		"n=3%00": "1", "every=7": "1", "every=-1&n=2": "2", "play=yes&n=1": "1", "n=%3Cscript%3E": "1",
	} {
		response, body := f.ownerS.get(base + "?" + query)
		if response.StatusCode != http.StatusOK {
			t.Errorf("%s: %d", query, response.StatusCode)
			continue
		}
		place := slidePlacePattern.FindStringSubmatch(body)
		if place == nil || place[1] != wantPosition || place[2] != "4" {
			t.Errorf("%s: position %v, want %s of 4", query, place, wantPosition)
		}
		if strings.Contains(body, "<script>") {
			t.Errorf("%s reflected markup", query)
		}
		if every := regexp.MustCompile(`data-interval="(\d+)"`).FindStringSubmatch(body); every == nil || !slices.Contains([]string{"3", "5", "10", "20"}, every[1]) {
			t.Errorf("%s: interval %v", query, every)
		}
	}
	h, owner, album := setupAlbumPage(t)
	response, body := h.sessionFor(t, owner.ID).get("/a/" + album.Slug + "/slideshow?play=1&n=5")
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "nothing in this album to show") || strings.Contains(body, "http-equiv") {
		t.Fatal("an empty album's slideshow", response.StatusCode)
	}
}

// Property: whatever the address says, the slideshow lands on a slide that
// exists at an interval it offers, and stepping wraps round exactly.
func TestSlideshowStateProperties(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 11))
	for range 5000 {
		total := r.IntN(40)
		q := url.Values{}
		if r.IntN(4) > 0 {
			q.Set("n", strconv.Itoa(r.IntN(100)-20))
		}
		if r.IntN(4) > 0 {
			q.Set("every", strconv.Itoa(r.IntN(30)-3))
		}
		if r.IntN(2) == 0 {
			q.Set("play", "1")
		}
		state := readSlideshowState(q, total)
		if state.Position < 1 || state.Position > max(total, 1) {
			t.Fatalf("%v of %d: position %d", q, total, state.Position)
		}
		if !slices.Contains(slideshowIntervals, state.Interval) {
			t.Fatalf("%v: interval %d", q, state.Interval)
		}
		if state.Playing != (q.Get("play") == "1") {
			t.Fatalf("%v: playing %v", q, state.Playing)
		}
		if total == 0 {
			continue
		}
		if back := state.step(1, total).step(-1, total); back != state {
			t.Fatalf("next then previous from %v of %d gave %v", state, total, back)
		}
		around := state
		for range total {
			around = around.step(1, total)
			if around.Position < 1 || around.Position > total {
				t.Fatalf("stepped off the slideshow: %v of %d", around, total)
			}
		}
		if around != state {
			t.Fatalf("stepping %d times from %v of %d gave %v", total, state, total, around)
		}
		parsed, err := url.Parse(slideshowURL("/a/x/slideshow", state))
		if err != nil || readSlideshowState(parsed.Query(), total) != state {
			t.Fatalf("the address of %v does not read back: %v", state, err)
		}
	}
}

// readZip opens a downloaded archive and returns each entry's content by
// name, checking every name is a plain local file name.
func readZip(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	out := map[string][]byte{}
	for _, entry := range archive.File {
		if !filepath.IsLocal(entry.Name) || strings.ContainsAny(entry.Name, `/\`) {
			t.Errorf("unsafe entry name %q", entry.Name)
		}
		if _, seen := out[entry.Name]; seen {
			t.Errorf("repeated entry name %q", entry.Name)
		}
		reader, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		_ = reader.Close()
		out[entry.Name] = content
	}
	return out
}

func zipNames(entries map[string][]byte) []string {
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func TestAlbumZipHoldsExactlyWhatEachViewerMayOpen(t *testing.T) {
	f := newShareFixture(t)
	viewer := f.h.seedUser("zip-viewer")
	path := "/a/" + f.album.Slug + "/download"
	for _, c := range []struct {
		name  string
		user  *models.User
		files []string
	}{
		{"owner", f.owner, []string{"guest-members", "guest-public", "owner-members", "owner-private"}},
		{"contributor", f.contributor, []string{"guest-members", "guest-private", "guest-public", "owner-members"}},
		{"member", viewer, []string{"guest-members", "guest-public", "owner-members"}},
	} {
		s := f.h.sessionFor(t, c.user.ID)
		response, data := s.getBytes(path)
		if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "application/zip" {
			t.Fatalf("%s: %d %s", c.name, response.StatusCode, data)
		}
		if disposition := response.Header.Get("Content-Disposition"); !strings.HasPrefix(disposition, "attachment;") || !strings.Contains(disposition, "Family") {
			t.Errorf("%s: disposition %q", c.name, disposition)
		}
		if !strings.Contains(response.Header.Get("Cache-Control"), "no-store") {
			t.Errorf("%s: the zip may be cached", c.name)
		}
		entries := readZip(t, data)
		want := make([]string, 0, len(c.files))
		for _, name := range c.files {
			want = append(want, name+".jpg")
		}
		if got := zipNames(entries); !slices.Equal(got, want) {
			t.Fatalf("%s got %v, want %v", c.name, got, want)
		}
		// Each copy is byte for byte what the viewer gets opening the file.
		for _, name := range c.files {
			_, raw := s.getBytes("/f/" + f.ids[name] + "/raw")
			if !bytes.Equal(entries[name+".jpg"], raw) {
				t.Errorf("%s: %s in the zip differs from the file they may open", c.name, name)
			}
		}
	}
	// A signed-out visitor is sent to sign in, and an album the viewer may
	// not see does not exist for them.
	if response, _ := f.h.newSession(t).getBytes(path); response.StatusCode == http.StatusOK {
		t.Fatal("signed-out visitor downloaded the album")
	}
	private, err := f.h.store.CreateAlbum(t.Context(), f.owner.ID, store.AlbumInput{Title: "Diary", Visibility: models.VisibilityPrivate, Access: models.AlbumAccessOwner})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.h.store.AddFileToAlbum(t.Context(), private.ID, f.ids["owner-members"]); err != nil {
		t.Fatal(err)
	}
	if response, _ := f.h.sessionFor(t, viewer.ID).getBytes("/a/" + private.Slug + "/download"); response.StatusCode != http.StatusNotFound {
		t.Fatal("a member downloaded somebody's private album", response.StatusCode)
	}
}

func TestSharedZipNeedsTheLinkToAllowItAndStripsMetadata(t *testing.T) {
	f := newShareFixture(t)
	viewOnly := f.makeLink(t, f.ownerS, url.Values{"days": {"7"}})
	guest := f.h.newSession(t)
	response, body := guest.get("/s/" + viewOnly + "/download")
	if response.StatusCode != http.StatusForbidden || !strings.Contains(body, "does not include downloading") {
		t.Fatal("a view-only link downloaded the album", response.StatusCode)
	}
	if _, page := guest.get("/s/" + viewOnly); strings.Contains(page, "/download") || !strings.Contains(page, "/slideshow") {
		t.Fatal("a view-only link's page offers the download, or no slideshow")
	}

	downloads := f.makeLink(t, f.ownerS, url.Values{"days": {"7"}, "allow_download": {"1"}})
	_, page := guest.get("/s/" + downloads)
	if !strings.Contains(page, `href="/s/`+downloads+`/download"`) {
		t.Fatal("the link's page does not offer the download")
	}
	response, data := guest.getBytes("/s/" + downloads + "/download")
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "application/zip" {
		t.Fatal("download", response.StatusCode, string(data))
	}
	assertGuestHeaders(t, response, "download")
	entries := readZip(t, data)
	if got, want := zipNames(entries), []string{"guest-public.jpg", "owner-members.jpg", "owner-private.jpg"}; !slices.Equal(got, want) {
		t.Fatalf("guest zip %v, want %v", got, want)
	}
	for name, content := range entries {
		if bytes.Contains(content, []byte(gpsMarker)) {
			t.Errorf("%s reached the guest with its location", name)
		}
		id := f.ids[strings.TrimSuffix(name, ".jpg")]
		if _, raw := guest.getBytes("/s/" + downloads + "/f/" + id + "/raw"); !bytes.Equal(raw, content) {
			t.Errorf("%s differs from the copy the link serves", name)
		}
	}
	if _, own := f.ownerS.getBytes("/f/" + f.ids["owner-private"] + "/raw"); !bytes.Contains(own, []byte(gpsMarker)) {
		t.Fatal("fixture: the owner's original has no location to protect")
	}

	// Revoking the link stops the download with it.
	links, err := f.h.store.AlbumLinks(t.Context(), f.album.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if !link.AllowDownload {
			continue
		}
		if response, _ := f.ownerS.post(fmt.Sprintf("/a/%s/links/%d/revoke", f.album.Slug, link.ID), url.Values{}); response.StatusCode != http.StatusOK {
			t.Fatal("revoke", response.StatusCode)
		}
	}
	if response, _ := guest.getBytes("/s/" + downloads + "/download"); response.StatusCode != http.StatusNotFound {
		t.Fatal("a revoked link still downloads", response.StatusCode)
	}
}

func TestAlbumLinkDownloadOptionIsStoredAndShown(t *testing.T) {
	f := newShareFixture(t)
	_, page := f.ownerS.get("/a/" + f.album.Slug)
	if !strings.Contains(page, `name="allow_download" value="1">`) {
		t.Fatal("the links panel has no unticked download option", page)
	}
	f.makeLink(t, f.ownerS, url.Values{"label": {"view"}})
	f.makeLink(t, f.ownerS, url.Values{"label": {"zip"}, "allow_download": {"1"}})
	links, err := f.h.store.AlbumLinks(t.Context(), f.album.ID)
	if err != nil || len(links) != 2 {
		t.Fatal(links, err)
	}
	for _, link := range links {
		if link.AllowDownload != (link.Label == "zip") {
			t.Errorf("link %q stored allow_download=%v", link.Label, link.AllowDownload)
		}
	}
	_, page = f.ownerS.get("/a/" + f.album.Slug)
	if !strings.Contains(page, "download allowed") || !strings.Contains(page, "view only") {
		t.Fatal("the list does not say which links allow downloads")
	}
	// A form that comes back with an error keeps the box as it was.
	response, body := f.ownerS.post("/a/"+f.album.Slug+"/links", url.Values{"days": {"abc"}, "allow_download": {"1"}})
	if response.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, `name="allow_download" value="1" checked>`) {
		t.Fatal("the download option was lost on an error", response.StatusCode)
	}
}

func TestAlbumZipRefusesOverTheLimitsWithAClearMessage(t *testing.T) {
	t.Run("count", func(t *testing.T) {
		h, owner, album := setupAlbumPage(t)
		now := time.Now()
		for i := range maxAlbumZipFiles + 1 {
			seedAlbumPageFile(t, h, owner.ID, fmt.Sprintf("many-%04d", i), now, models.VisibilityPublic, nil, album)
		}
		response, body := h.sessionFor(t, owner.ID).get("/a/" + album.Slug + "/download")
		if response.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, fmt.Sprintf("has %d files, and a download can hold at most %d", maxAlbumZipFiles+1, maxAlbumZipFiles)) {
			t.Fatal("over the file limit", response.StatusCode)
		}
	})
	t.Run("size", func(t *testing.T) {
		h, owner, album := setupAlbumPage(t)
		seedAlbumPageFile(t, h, owner.ID, "huge-1", time.Now(), models.VisibilityPublic, nil, album)
		seedAlbumPageFile(t, h, owner.ID, "huge-2", time.Now(), models.VisibilityPublic, nil, album)
		if _, err := h.store.DB().ExecContext(t.Context(), `UPDATE files SET size = ? WHERE id LIKE 'huge-%'`, int64(maxAlbumZipBytes/2+1)); err != nil {
			t.Fatal(err)
		}
		response, body := h.sessionFor(t, owner.ID).get("/a/" + album.Slug + "/download")
		if response.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "a download can be at most 4") {
			t.Fatal("over the size limit", response.StatusCode, body)
		}
	})
	t.Run("empty", func(t *testing.T) {
		h, owner, album := setupAlbumPage(t)
		response, body := h.sessionFor(t, owner.ID).get("/a/" + album.Slug + "/download")
		if response.StatusCode != http.StatusNotFound || !strings.Contains(body, "nothing in this album you can download") {
			t.Fatal("empty album", response.StatusCode)
		}
	})
	t.Run("busy", func(t *testing.T) {
		h, owner, album := setupAlbumPage(t)
		seedAlbumPageFile(t, h, owner.ID, "one", time.Now(), models.VisibilityPublic, nil, album)
		h.srv.albumZips = &gate{slots: make(chan struct{}, 1), wait: 10 * time.Millisecond}
		release, ok := h.srv.albumZips.acquire(t.Context())
		if !ok {
			t.Fatal("could not take the only slot")
		}
		defer release()
		response, body := h.sessionFor(t, owner.ID).get("/a/" + album.Slug + "/download")
		if response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") == "" || !strings.Contains(body, "try again") {
			t.Fatal("a busy server did not say so", response.StatusCode)
		}
	})
}

// Files whose content cannot be sent are left out and named in a note, and
// the rest of the zip is still whole.
func TestAlbumZipListsWhatItCouldNotInclude(t *testing.T) {
	h, owner, album := setupAlbumPage(t)
	seedAlbumPageFile(t, h, owner.ID, "gone-1", time.Now(), models.VisibilityPublic, nil, album)
	seedAlbumPageFile(t, h, owner.ID, "gone-2", time.Now(), models.VisibilityPublic, nil, album)
	response, data := h.sessionFor(t, owner.ID).getBytes("/a/" + album.Slug + "/download")
	if response.StatusCode != http.StatusOK {
		t.Fatal(response.StatusCode)
	}
	entries := readZip(t, data)
	note, ok := entries[zipSkippedName]
	if !ok || len(entries) != 1 {
		t.Fatalf("entries %v", zipNames(entries))
	}
	for _, name := range []string{"gone-1.png", "gone-2.png"} {
		if !strings.Contains(string(note), name) {
			t.Errorf("the note does not name %s: %s", name, note)
		}
	}
}

func TestSafeZipNameRefusesEscapes(t *testing.T) {
	for in, want := range map[string]string{
		"holiday.jpg":            "holiday.jpg",
		"../../etc/passwd":       "_.._etc_passwd",
		`..\..\windows\win.ini`:  `_.._windows_win.ini`,
		"/abs/path.png":          "_abs_path.png",
		"C:\\boot.ini":           "C__boot.ini",
		"..":                     "",
		".":                      "",
		"   ":                    "",
		"///":                    "",
		".hidden":                "hidden",
		"name.":                  "name",
		"a\x00b\nc.jpg":          "a_b_c.jpg",
		"what?<>|\"*.png":        "what.png",
		"bad\xffutf8.jpg":        "badutf8.jpg",
		"rtl\u202egnp.exe":       "rtlgnp.exe",
		"Résumé photo.jpeg":      "Résumé photo.jpeg",
		strings.Repeat("é", 300): strings.Repeat("é", maxZipNameRunes),
	} {
		if got := safeZipName(in); got != want {
			t.Errorf("safeZipName(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("x", 500) + ".jpeg"
	if got := safeZipName(long); utf8.RuneCountInString(got) != maxZipNameRunes || !strings.HasSuffix(got, ".jpeg") {
		t.Errorf("a long name lost its extension or length: %q", got)
	}
	if got := zipArchiveName("../Trip"); got != "_Trip.zip" {
		t.Errorf("archive name %q", got)
	}
	if got := zipArchiveName(".."); got != "album.zip" {
		t.Errorf("archive name for an empty title %q", got)
	}
}

// Property: any name at all becomes one plain local file name, and the names
// in one archive never repeat, whatever case they differ in.
func TestZipNamesAreAlwaysSafeAndUnique(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 5))
	alphabet := []rune("aA./\\:..\x00\n *?\"<>|é漢\u202e\ufeff-_ ")
	namer := zipNamer{used: map[string]bool{strings.ToLower(zipSkippedName): true}}
	seen := map[string]bool{strings.ToLower(zipSkippedName): true}
	for i := range 3000 {
		runes := make([]rune, r.IntN(200))
		for j := range runes {
			runes[j] = alphabet[r.IntN(len(alphabet))]
		}
		if i%7 == 0 {
			runes = []rune("Not included.txt")
		}
		file := &models.File{ID: fmt.Sprintf("id%d", i), OriginalName: string(runes), Ext: "jpg"}
		name := namer.name(file)
		if !filepath.IsLocal(name) || strings.ContainsAny(name, `/\:`) || name == "." || name == ".." || !utf8.ValidString(name) {
			t.Fatalf("%q became the unsafe %q", file.OriginalName, name)
		}
		if strings.IndexFunc(name, unicode.IsControl) >= 0 {
			t.Fatalf("%q kept a control character: %q", file.OriginalName, name)
		}
		if seen[strings.ToLower(name)] {
			t.Fatalf("%q repeats a name already used", name)
		}
		seen[strings.ToLower(name)] = true
	}
}

func TestFolkweaveShareURLEncodesEverything(t *testing.T) {
	link := "https://photos.example.org/s/shr_abc_def"
	for base, wantPath := range map[string]string{
		"https://people.example.org":         "/share",
		"https://people.example.org/":        "/share",
		"https://example.org/folk":           "/folk/share",
		"https://example.org/folk/":          "/folk/share",
		"http://localhost:8082/a%20b/":       "/a b/share",
		"https://example.org/folk?ignored=1": "/folk/share",
	} {
		for _, title := range []string{"Trip", "A & B ? # = + % / \\", "<script>alert(1)</script>", "Été 漢字 \u202e", "", "line\nbreak"} {
			got, err := folkweaveShareURL(base, link, title)
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(got)
			if err != nil {
				t.Fatalf("%s: %v", got, err)
			}
			q := u.Query()
			if u.Path != wantPath || q.Get("url") != link || q.Get("text") != title || len(q) != 2 || u.Fragment != "" {
				t.Errorf("%q + %q gave %s (path %q, query %v)", base, title, got, u.Path, q)
			}
			if strings.ContainsAny(u.RawQuery, " <>#\n") {
				t.Errorf("%s leaves characters unencoded", got)
			}
		}
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		b := make([]byte, r.IntN(60))
		for i := range b {
			b[i] = byte(r.IntN(256))
		}
		title := strings.ToValidUTF8(string(b), "?")
		got, err := folkweaveShareURL("https://example.org/folk", link+"?x="+title, title)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(got)
		if err != nil || u.Query().Get("text") != title || u.Query().Get("url") != link+"?x="+title || u.Host != "example.org" {
			t.Fatalf("%q did not round-trip: %s %v", title, got, err)
		}
	}
}

func TestFolkweaveAddressComesFromTheAppsSetting(t *testing.T) {
	for apps, want := range map[string]string{
		"": "",
		`[{"id":"folkweave","url":"https://people.example.org/folk"}]`:                                      "https://people.example.org/folk",
		`[{"id":"imvault","url":"https://p.example.org"},{"id":"folkweave","url":"https://f.example.org"}]`: "https://f.example.org",
		`[{"id":"witmoot","url":"https://w.example.org"}]`:                                                  "",
		`not json`: "",
		`[{"id":"folkweave","url":"javascript:alert(1)"}]`: "",
	} {
		if got := folkweaveAddress(apps); got != want {
			t.Errorf("folkweaveAddress(%q) = %q, want %q", apps, got, want)
		}
	}
	t.Setenv("IMVAULT_APPS", `[{"id":"folkweave","url":"https://people.example.org/folk"}]`)
	h := newHarness(t)
	if h.srv.folkweaveURL != "https://people.example.org/folk" {
		t.Fatal("the server did not read Folkweave from IMVAULT_APPS", h.srv.folkweaveURL)
	}
}

func TestShareToFolkweaveMakesALinkAndOpensTheComposer(t *testing.T) {
	f := newShareFixture(t)
	path := "/a/" + f.album.Slug + "/folkweave"
	if _, page := f.ownerS.get("/a/" + f.album.Slug); strings.Contains(page, "Share to Folkweave") {
		t.Fatal("the form is offered with no Folkweave in the suite")
	}
	if response, _ := f.ownerS.post(path, url.Values{"days": {"7"}}); response.StatusCode != http.StatusNotFound {
		t.Fatal("sharing to a Folkweave that is not configured", response.StatusCode)
	}

	f.h.srv.folkweaveURL = "https://example.org/folk/"
	if _, page := f.ownerS.get("/a/" + f.album.Slug); !strings.Contains(page, `action="/a/`+f.album.Slug+`/folkweave"`) {
		t.Fatal("the owner is not offered the form", page)
	}
	contributor := f.h.sessionFor(t, f.contributor.ID)
	if _, page := contributor.get("/a/" + f.album.Slug); strings.Contains(page, "Share to Folkweave") {
		t.Fatal("a contributor is offered the form")
	}
	if response, _ := contributor.post(path, url.Values{"days": {"7"}}); response.StatusCode != http.StatusForbidden {
		t.Fatal("a contributor shared the album", response.StatusCode)
	}

	response, _ := f.ownerS.post(path, url.Values{"days": {"7"}, "allow_download": {"1"}, "label": {"ignored"}})
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("share to Folkweave", response.StatusCode, response.Header)
	}
	target, err := url.Parse(response.Header.Get("Location"))
	if err != nil || target.Scheme != "https" || target.Host != "example.org" || target.Path != "/folk/share" {
		t.Fatal("redirect target", response.Header.Get("Location"), err)
	}
	if target.Query().Get("text") != f.album.Title {
		t.Fatalf("text = %q, want the album title %q", target.Query().Get("text"), f.album.Title)
	}
	shared, err := url.Parse(target.Query().Get("url"))
	if err != nil || !shared.IsAbs() || !shareCodePattern.MatchString(shared.Path) {
		t.Fatal("the shared url is not an absolute share link", target.Query().Get("url"))
	}
	guest := f.h.newSession(t)
	if response, _ := guest.get(shared.Path); response.StatusCode != http.StatusOK {
		t.Fatal("the shared link does not open", response.StatusCode)
	}
	if response, _ := guest.get(shared.Path + "/download"); response.StatusCode != http.StatusForbidden {
		t.Fatal("a Folkweave link allows the download", response.StatusCode)
	}
	links, err := f.h.store.AlbumLinks(t.Context(), f.album.ID)
	if err != nil || len(links) != 1 || links[0].Label != folkweaveLinkLabel || links[0].AllowDownload {
		t.Fatal("the link is not listed as shared to Folkweave", links, err)
	}
	if days := links[0].ExpiresAt.Sub(links[0].CreatedAt); days != 7*24*time.Hour {
		t.Fatal("the link does not last the chosen time", days)
	}
}

func TestShareToFolkweaveRefusesBadFormsAndTheCap(t *testing.T) {
	f := newShareFixture(t)
	f.h.srv.folkweaveURL = "https://example.org"
	path := "/a/" + f.album.Slug + "/folkweave"
	for _, days := range []string{"abc", "-1", "366", "1e3", "99999999999999999999"} {
		response, _ := f.ownerS.post(path, url.Values{"days": {days}})
		location := response.Header.Get("Location")
		if response.StatusCode != http.StatusSeeOther || !strings.HasPrefix(location, "/a/"+f.album.Slug) {
			t.Errorf("days=%q: %d %s", days, response.StatusCode, location)
			continue
		}
		if _, page := f.ownerS.get(location); !strings.Contains(page, "Choose how long the link works") {
			t.Errorf("days=%q: the owner is not told what is wrong", days)
		}
	}
	if links, _ := f.h.store.AlbumLinks(t.Context(), f.album.ID); len(links) != 0 {
		t.Fatal("bad forms made links", len(links))
	}
	for range sharelinks.MaxActivePerAlbum {
		f.makeLink(t, f.ownerS, url.Values{})
	}
	response, _ := f.ownerS.post(path, url.Values{"days": {"7"}})
	if response.StatusCode != http.StatusSeeOther || !strings.HasPrefix(response.Header.Get("Location"), "/a/"+f.album.Slug) {
		t.Fatal("the cap did not send the owner back", response.StatusCode, response.Header.Get("Location"))
	}
	if links, _ := f.h.store.AlbumLinks(t.Context(), f.album.ID); len(links) != sharelinks.MaxActivePerAlbum {
		t.Fatal("sharing to Folkweave passed the link cap", len(links))
	}
	// Without the form's token the request is refused before anything is made.
	req, err := http.NewRequest(http.MethodPost, f.h.server.URL+path, strings.NewReader("days=7"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := f.ownerS.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, resp.Body)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatal("a post without a CSRF token", resp.StatusCode)
	}
}
