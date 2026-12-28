// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"html"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/comfylib/sharelink"

	"imvault/internal/models"
	"imvault/internal/store"
)

var (
	viewerTag  = regexp.MustCompile(`<[a-z]+ [^>]*data-viewer(?:-item)?="[^>]*>`)
	viewerAttr = regexp.MustCompile(` (data-viewer[a-z-]*)="([^"]*)"`)
)

// viewerPage is what the viewer's script reads from a page: its listing and
// the items in it.
type viewerPage struct {
	list  map[string]string
	items []map[string]string
}

func (p viewerPage) ids() []string {
	ids := make([]string, len(p.items))
	for i, item := range p.items {
		ids[i] = item["data-viewer-item"]
	}
	return ids
}

func readViewer(body string) viewerPage {
	var page viewerPage
	for _, tag := range viewerTag.FindAllString(body, -1) {
		attrs := map[string]string{}
		for _, m := range viewerAttr.FindAllStringSubmatch(tag, -1) {
			attrs[m[1]] = html.UnescapeString(m[2])
		}
		switch {
		case attrs["data-viewer-item"] != "":
			page.items = append(page.items, attrs)
		case attrs["data-viewer"] == "list" || attrs["data-viewer"] == "photo":
			page.list = attrs
		}
	}
	return page
}

// checkViewerSchema holds a page to what viewer.js relies on.
func checkViewerSchema(t *testing.T, name string, page viewerPage, guest bool) {
	t.Helper()
	first, err := strconv.Atoi(page.list["data-viewer-first"])
	total, totalErr := strconv.Atoi(page.list["data-viewer-total"])
	if err != nil || totalErr != nil || first < 1 || first-1+len(page.items) > total {
		t.Errorf("%s: %d items from %v do not fit the listing", name, len(page.items), page.list)
	}
	for _, item := range page.items {
		id := item["data-viewer-item"]
		prefix := "/f/" + id
		if guest {
			prefix = "f/" + id
		}
		if !strings.HasPrefix(item["data-viewer-src"], prefix+"/preview?v=") || !strings.HasPrefix(item["data-viewer-thumb"], prefix+"/thumb?v=") {
			t.Errorf("%s: %s does not use its renditions: %v", name, id, item)
		}
		if !slices.Contains([]string{viewerPhoto, viewerAnimation, viewerClip}, item["data-viewer-kind"]) || item["data-viewer-label"] == "" {
			t.Errorf("%s: %s has no kind or label: %v", name, id, item)
		}
		for _, key := range []string{"data-viewer-width", "data-viewer-height"} {
			if n, err := strconv.Atoi(item[key]); err != nil || n < 0 {
				t.Errorf("%s: %s has %s %q", name, id, key, item[key])
			}
		}
		for _, key := range []string{"data-viewer-full", "data-viewer-clip", "data-viewer-download"} {
			if got := item[key]; got != "" && got != prefix+"/raw" {
				t.Errorf("%s: %s has %s %q", name, id, key, got)
			}
		}
		if (item["data-viewer-kind"] == viewerClip) != (item["data-viewer-clip"] != "") {
			t.Errorf("%s: %s should name a clip exactly when it is one: %v", name, id, item)
		}
		leads := strings.HasPrefix(item["data-viewer-page"], prefix) && item["data-viewer-download"] == ""
		if guest {
			leads = item["data-viewer-page"] == "" && item["data-viewer-download"] != ""
		}
		if !leads {
			t.Errorf("%s: %s leads to the wrong place: %v", name, id, item)
		}
	}
}

// walk reads a listing the way the viewer does, from page to page, and
// returns every file it reaches in order.
func walk(t *testing.T, s *session, path string, guest bool) []string {
	t.Helper()
	at, err := url.Parse(path)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for range 20 {
		response, body := s.get(at.String())
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s answered %d", at, response.StatusCode)
		}
		page := readViewer(body)
		checkViewerSchema(t, at.String(), page, guest)
		if got := page.list["data-viewer-first"]; got != strconv.Itoa(len(ids)+1) {
			t.Errorf("%s starts at %s after %d files", at, got, len(ids))
		}
		if (len(ids) > 0) != (page.list["data-viewer-prev"] != "") {
			t.Errorf("%s has the wrong previous page: %v", at, page.list)
		}
		ids = append(ids, page.ids()...)
		next := page.list["data-viewer-next"]
		if next == "" {
			if total := page.list["data-viewer-total"]; total != strconv.Itoa(len(ids)) {
				t.Errorf("%s: reached %d of %s files", path, len(ids), total)
			}
			return ids
		}
		at, err = at.Parse(next)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Fatalf("%s never ends", path)
	return nil
}

func TestViewerItemUsesRenditionsAndTheRightOriginal(t *testing.T) {
	photo := models.File{ID: "abc", Kind: models.KindImage, Mime: "image/jpeg", PreviewKey: "p", ThumbKey: "t", OriginalName: "lake.jpg", Width: 4000, Height: 3000}
	for name, c := range map[string]struct {
		change func(*models.File)
		want   viewerItem
	}{
		"photo":           {func(*models.File) {}, viewerItem{Kind: viewerPhoto, Label: "lake.jpg", Full: "/f/abc/raw", Width: 4000, Height: 3000}},
		"described":       {func(f *models.File) { f.Description = "At the lake" }, viewerItem{Kind: viewerPhoto, Label: "At the lake", Full: "/f/abc/raw", Width: 4000, Height: 3000}},
		"turned":          {func(f *models.File) { f.Rotation = 90 }, viewerItem{Kind: viewerPhoto, Label: "lake.jpg", Width: 3000, Height: 4000}},
		"upside down":     {func(f *models.File) { f.Rotation = 180 }, viewerItem{Kind: viewerPhoto, Label: "lake.jpg", Width: 4000, Height: 3000}},
		"no preview":      {func(f *models.File) { f.PreviewKey = "" }, viewerItem{Kind: viewerPhoto, Label: "lake.jpg", Width: 4000, Height: 3000}},
		"not for the web": {func(f *models.File) { f.Mime = "image/tiff" }, viewerItem{Kind: viewerPhoto, Label: "lake.jpg", Width: 4000, Height: 3000}},
		"animation":       {func(f *models.File) { f.Kind = models.KindAnimated }, viewerItem{Kind: viewerAnimation, Label: "lake.jpg", Width: 4000, Height: 3000}},
		"clip":            {func(f *models.File) { f.Kind = models.KindVideo }, viewerItem{Kind: viewerClip, Label: "lake.jpg", Clip: "/f/abc/raw", Width: 4000, Height: 3000}},
	} {
		file := photo
		c.change(&file)
		want := c.want
		want.ID, want.Page, want.Src, want.Thumb = "abc", "/f/abc?x=1", file.PreviewURL(), file.ThumbURL()
		if got := newViewerItem(&file, "/f/abc?x=1"); got != want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
		guest := newGuestViewerItem(&file, "Photo 1")
		if guest.Page != "" || guest.Label != "Photo 1" || guest.Download != "f/abc/raw" {
			t.Errorf("%s: guest item %+v", name, guest)
		}
		for _, address := range []string{guest.Src, guest.Thumb, guest.Clip, guest.Full} {
			if strings.HasPrefix(address, "/") {
				t.Errorf("%s: a guest would leave the share link for %s", name, address)
			}
		}
	}
}

// Every listing the viewer opens from describes itself and carries it once.
func TestListingsCarryTheViewer(t *testing.T) {
	h, owner, album := setupAlbumPage(t)
	now := time.Now().UTC()
	for i := range defaultPageSize + 2 {
		id := fmt.Sprintf("listed%02d", i)
		seedAlbumPageFile(t, h, owner.ID, id, now.Add(time.Duration(-i)*time.Second), models.VisibilityPublic, nil, album)
		if err := h.store.SetFavorite(t.Context(), owner.ID, id, true); err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.AddTag(t.Context(), id, &owner.ID, "Lake"); err != nil {
			t.Fatal(err)
		}
	}
	s := h.sessionFor(t, owner.ID)
	for _, path := range []string{"/gallery", "/gallery?q=listed&sort=taken", "/recent", "/favorites", "/favorites?q=listed",
		"/a/" + album.Slug, "/tags/" + owner.Username + "/lake"} {
		if got := walk(t, s, path, false); len(got) != defaultPageSize+2 {
			t.Errorf("%s reached %d files", path, len(got))
		}
		_, body := s.get(path)
		if strings.Count(body, "data-viewer-dialog") != 1 || strings.Count(body, `<script src="/static/js/viewer.js" defer></script>`) != 1 {
			t.Errorf("%s does not carry the viewer exactly once", path)
		}
		// The tiles stay ordinary links for anybody without JavaScript.
		for _, item := range readViewer(body).items {
			if !strings.Contains(body, `<a class="thumb" href="`+html.EscapeString(item["data-viewer-page"])+`"`) {
				t.Errorf("%s: no plain link to %s", path, item["data-viewer-page"])
			}
		}
	}
	_, body := h.newSession(t).get("/")
	if page := readViewer(body); page.list == nil || len(page.items) == 0 || !strings.Contains(body, "data-viewer-dialog") {
		t.Error("the front page's photos do not open in the viewer")
	}
	// Choosing files for an album is not browsing them.
	other, err := h.store.CreateAlbum(t.Context(), owner.ID, store.AlbumInput{Title: "Empty", Visibility: models.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	_, body = s.get("/a/" + other.Slug)
	picker := body[strings.Index(body, `id="album-add"`):]
	picker = picker[:strings.Index(picker, "</form>\n    ")]
	if !strings.Contains(picker, `class="thumb"`) || strings.Contains(picker, `data-viewer="`) {
		t.Error("the album's file picker opens the viewer")
	}
}

// Whatever mix of files an album holds, following the viewer's pages reaches
// exactly the ones each person may see, once each, and never one that is
// private to somebody else, expired or in the Trash.
func TestViewerReachesExactlyWhatEachPersonMaySee(t *testing.T) {
	h, owner, album := setupAlbumPage(t)
	member := h.seedUser("viewer-member")
	token := publicMint(t, h, album.ID, owner.ID)
	random := rand.New(rand.NewPCG(20261228, 4))
	now := time.Now().UTC()
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	want := map[string]map[string]bool{"owner": {}, "member": {}, "anonymous": {}, "guest": {}}
	levels := []models.Visibility{models.VisibilityPublic, models.VisibilityMembers, models.VisibilityPrivate}
	for i := range 160 {
		id := fmt.Sprintf("mixed%03d", i)
		uploader, level := owner.ID, levels[random.IntN(3)]
		if random.IntN(3) == 0 {
			uploader = member.ID
		}
		var expires *time.Time
		fate := random.IntN(8)
		switch fate {
		case 0:
			expires = &past
		case 1:
			expires = &future
		}
		seedAlbumPageFile(t, h, uploader, id, now, level, expires, album)
		if fate == 2 {
			if err := h.store.TrashFile(t.Context(), id, uploader, now); err != nil {
				t.Fatal(err)
			}
		}
		if fate == 0 || fate == 2 {
			continue
		}
		public := level == models.VisibilityPublic
		shared := public || level == models.VisibilityMembers
		want["owner"][id] = shared || uploader == owner.ID
		want["member"][id] = shared || uploader == member.ID
		want["anonymous"][id] = public
		want["guest"][id] = public || uploader == owner.ID
	}
	for who, visit := range map[string]struct {
		s    *session
		path string
	}{
		"owner":     {h.sessionFor(t, owner.ID), "/a/" + album.Slug},
		"member":    {h.sessionFor(t, member.ID), "/a/" + album.Slug},
		"anonymous": {h.newSession(t), "/a/" + album.Slug},
		"guest":     {h.newSession(t), "/s/" + token + "/view"},
	} {
		got := walk(t, visit.s, visit.path, who == "guest")
		seen := map[string]bool{}
		for _, id := range got {
			if seen[id] {
				t.Errorf("%s reaches %s twice", who, id)
			}
			seen[id] = true
			if !want[who][id] {
				t.Errorf("%s reaches %s, which they may not see", who, id)
			}
		}
		for id, visible := range want[who] {
			if visible && !seen[id] {
				t.Errorf("%s never reaches %s", who, id)
			}
		}
	}
}

func publicMint(t *testing.T, h *harness, albumID, member int64) string {
	t.Helper()
	return shareFixture{h: h}.mint(t, albumID, member)
}

// The guest viewer has a script of its own, so it has a page and a policy of
// its own: this origin's script and requests and nothing else. It holds no
// more than the album page does.
func TestSharedViewerPolicyAndPrivacy(t *testing.T) {
	f, forbidden := publicFixture(t)
	code := f.mint(t, f.album.ID, f.owner.ID)
	response, body := f.h.newSession(t).get("/s/" + code + "/view")
	if response.StatusCode != http.StatusOK {
		t.Fatal("viewer", response.StatusCode)
	}
	assertGuestHeaders(t, response, "viewer")
	policy := response.Header.Get("Content-Security-Policy")
	for directive, want := range map[string]string{"script-src": "'self'", "connect-src": "'self'", "form-action": "'none'", "frame-ancestors": "'none'"} {
		found := regexp.MustCompile(`(?:^|; )` + directive + ` ([^;]*)`).FindStringSubmatch(policy)
		if found == nil || found[1] != want {
			t.Errorf("viewer policy %q should allow %s %s alone", policy, directive, want)
		}
	}
	if strings.Count(body, "<script") != 1 || !strings.Contains(body, `<script src="/static/js/viewer.js" defer></script>`) {
		t.Error("the guest viewer loads other scripts or none")
	}
	for _, secret := range append(forbidden, code, "owner-members.jpg", "htmx", "theme.js", " style=", " onclick=") {
		if strings.Contains(body, secret) {
			t.Errorf("the guest viewer holds %q", secret)
		}
	}
	page := readViewer(body)
	checkViewerSchema(t, "guest", page, true)
	got := page.ids()
	slices.Sort(got)
	want := []string{f.ids["owner-private"], f.ids["owner-members"], f.ids["guest-public"]}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the guest viewer lists %v, want %v", got, want)
	}

	// The album page leads to it, and still runs no script itself.
	response, album := f.h.newSession(t).get("/s/" + code + "/")
	if strings.Contains(album, "<script") || strings.Contains(album, "<dialog") || strings.Contains(response.Header.Get("Content-Security-Policy"), "script-src") {
		t.Error("the album page runs script")
	}
	for _, id := range want {
		if !strings.Contains(album, `<a href="view?open=`+id+`"`) {
			t.Errorf("the tile for %s does not lead to the viewer", id)
		}
		// What the viewer shows and what zooming in fetches carry no
		// location, even from the owner's own private photo.
		for _, rendition := range []string{"preview", "raw"} {
			response, data := f.h.newSession(t).getBytes("/s/" + code + "/f/" + id + "/" + rendition)
			if response.StatusCode != http.StatusOK || strings.Contains(string(data), gpsMarker) {
				t.Errorf("%s of %s: %d, or it carries a location", rendition, id, response.StatusCode)
			}
		}
	}
	if response, _ := f.h.newSession(t).post("/s/"+code+"/view", url.Values{}); response.StatusCode < 400 {
		t.Errorf("POST answered %d", response.StatusCode)
	}
}

// "open" can only name a file the page shows anyway. Anything else, a file
// hidden from the guest above all, gets exactly the page without it.
func TestSharedViewerOpensOnlyWhatItShows(t *testing.T) {
	f, _ := publicFixture(t)
	code := f.mint(t, f.album.ID, f.owner.ID)
	guest := f.h.newSession(t)
	_, plain := guest.get("/s/" + code + "/view")
	if strings.Contains(plain, "data-viewer-start") || strings.Contains(plain, "<noscript>") {
		t.Fatal("the viewer opens a photo nobody asked for")
	}
	id := f.ids["owner-members"]
	_, opened := guest.get("/s/" + code + "/view?open=" + id)
	if !strings.Contains(opened, `data-viewer-start="`+id+`"`) || !strings.Contains(opened, `<a href="f/`+id+`/preview?v=`) {
		t.Fatal("the photo asked for is not opened, or not shown without JavaScript")
	}
	for _, value := range []string{f.ids["guest-private"], f.ids["guest-members"], "owner-trashed", "owner-expired", "outside-album", "nobody", "",
		`"><script>alert(1)</script>`, "../" + id, id + "\x00", strings.Repeat("a", 5000), "\u202e" + id, strings.ToUpper(id) + "?"} {
		response, body := guest.get("/s/" + code + "/view?open=" + url.QueryEscape(value))
		if response.StatusCode != http.StatusOK || body != plain {
			t.Errorf("open=%.40q answers %d and differently from no photo", value, response.StatusCode)
		}
	}
}

// The photo being opened belongs to one page, and is not carried to others.
func TestSharedViewerPagesDoNotCarryTheOpenPhoto(t *testing.T) {
	h, owner, album := setupAlbumPage(t)
	now := time.Now().UTC()
	for i := range defaultPageSize + 1 {
		seedAlbumPageFile(t, h, owner.ID, fmt.Sprintf("paged%02d", i), now, models.VisibilityPrivate, nil, album)
	}
	code := publicMint(t, h, album.ID, owner.ID)
	guest := h.newSession(t)
	_, body := guest.get("/s/" + code + "/view?page=1&open=paged00")
	page := readViewer(body)
	if page.list["data-viewer-next"] != "?page=2" || strings.Contains(body, "open=paged00&amp;page") {
		t.Errorf("the next page is %q", page.list["data-viewer-next"])
	}
	_, second := guest.get("/s/" + code + "/?page=2")
	last := readViewer(second).ids()
	if len(last) != 1 || !strings.Contains(second, `href="view?page=2&amp;open=`+last[0]+`"`) {
		t.Errorf("a tile on the second page does not say which page it is on: %v", last)
	}
}

// A link that stops working stops the viewer with the same page as the album,
// whatever the reason, and so do the photos it would have fetched.
func TestSharedViewerStopsWithTheLink(t *testing.T) {
	f, _ := publicFixture(t)
	id := f.ids["owner-members"]
	stop := map[string]func(t *testing.T, code string){
		"expired": func(t *testing.T, code string) {
			key, _ := store.AlbumLinkScheme.Parse(code)
			if _, err := f.h.store.DB().ExecContext(t.Context(), `UPDATE album_links SET created_at = created_at - 100, expires_at = ? WHERE prefix = ?`,
				time.Now().Unix()-1, key.Prefix); err != nil {
				t.Fatal(err)
			}
		},
		"revoked": func(t *testing.T, code string) {
			link, err := f.h.srv.shareLinks.Resolve(t.Context(), code)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.h.srv.shareLinks.Revoke(t.Context(), sharelink.Actor{Member: f.owner.ID}, link.ID); err != nil {
				t.Fatal(err)
			}
		},
		"sharing off": func(t *testing.T, _ string) {
			if err := f.h.store.SetShareLinksEnabled(t.Context(), false); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := f.h.store.SetShareLinksEnabled(context.Background(), true); err != nil {
					t.Error(err)
				}
			})
		},
	}
	for name, stopLink := range stop {
		t.Run(name, func(t *testing.T) {
			code := f.mint(t, f.album.ID, f.owner.ID)
			guest := f.h.newSession(t)
			if response, _ := guest.get("/s/" + code + "/view"); response.StatusCode != http.StatusOK {
				t.Fatal("a working link answers", response.StatusCode)
			}
			stopLink(t, code)
			album, neutral := guest.get("/s/" + code + "/")
			for _, path := range []string{"view", "view?page=2", "view?open=" + id, "f/" + id + "/preview", "f/" + id + "/raw"} {
				response, body := guest.get("/s/" + code + "/" + path)
				if response.StatusCode != http.StatusNotFound || body != neutral ||
					response.Header.Get("Content-Security-Policy") != album.Header.Get("Content-Security-Policy") {
					t.Errorf("%s answers %d and differently from the album", path, response.StatusCode)
				}
			}
		})
	}
	for _, code := range []string{"nonsense", "shr_aaaaaaaaaaaa_" + strings.Repeat("a", 32), "%22%3E%3Cscript%3E"} {
		if response, body := f.h.newSession(t).get("/s/" + code + "/view"); response.StatusCode != http.StatusNotFound || strings.Contains(body, "<script") {
			t.Errorf("%s answers %d", code, response.StatusCode)
		}
	}
}

// From a photo's page the viewer reads the listing it was opened from, and
// only a listing the Back link would lead to.
func TestPhotoPageNamesItsListing(t *testing.T) {
	h, owner, album := setupAlbumPage(t)
	seedAlbumPageFile(t, h, owner.ID, "lakeshot", time.Now().UTC(), models.VisibilityPublic, nil, album)
	s := h.sessionFor(t, owner.ID)
	back := func(target string) string { return "/f/lakeshot?return_to=" + url.QueryEscape(target) }
	for path, want := range map[string]string{
		"/f/lakeshot":                                  "",
		"/f/lakeshot?from=gallery&q=lake":              "/gallery?q=lake#file-lakeshot",
		back("/a/" + album.Slug + "#file-lakeshot"):    "/a/" + album.Slug + "#file-lakeshot",
		back("/favorites?q=lake#file-lakeshot"):        "/favorites?q=lake#file-lakeshot",
		back("/recent#file-lakeshot"):                  "/recent#file-lakeshot",
		back("/duplicates/lakeshot#file-lakeshot"):     "",
		back("/a/" + album.Slug + "#file-other"):       "",
		back("//evil.example/a/x#file-lakeshot"):       "",
		back("https://evil.example/#file-lakeshot"):    "",
		back("javascript:alert(1)#file-lakeshot"):      "",
		back("/admin/files#file-lakeshot"):             "",
		back(`/recent?"onload="x"#file-lakeshot`) + "": `/recent?"onload="x"#file-lakeshot`,
	} {
		response, body := s.get(path)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s answered %d", path, response.StatusCode)
		}
		page := readViewer(body)
		if len(page.items) != 1 || page.list["data-viewer"] != "photo" {
			t.Fatalf("%s does not carry its photo: %+v", path, page)
		}
		if got := page.list["data-viewer-source"]; got != want {
			t.Errorf("%s reads %q, want %q", path, got, want)
		}
		if !strings.Contains(body, `<a href="/f/lakeshot/raw" title="Open the photo" data-viewer-open>`) || !strings.Contains(body, ">Open the original</a>") {
			t.Errorf("%s lost its plain link to the original", path)
		}
	}
	// A photo somebody may not see gives nothing for the viewer to read.
	seedAlbumPageFile(t, h, owner.ID, "hidden", time.Now().UTC(), models.VisibilityPrivate, nil, album)
	response, body := h.sessionFor(t, h.seedUser("somebody-else").ID).get("/f/hidden")
	if response.StatusCode != http.StatusNotFound || strings.Contains(body, "data-viewer") {
		t.Errorf("a private photo answers %d", response.StatusCode)
	}
}

// Descriptions are other people's text, and stay text in every attribute.
func TestViewerEscapesDescriptions(t *testing.T) {
	h, owner, album := setupAlbumPage(t)
	const hostile = "\"><img src=x onerror=alert(1)> '`{{.}}\n\u202elast"
	file := &models.File{ID: "hostile", UserID: &owner.ID, OriginalName: "x.png", Ext: "png", Mime: "image/png", Kind: models.KindImage,
		Size: 64, SHA256: albumPageBlob, Visibility: models.VisibilityPublic, CreatedAt: time.Now(), Description: hostile}
	if err := h.store.CreateFile(t.Context(), file); err != nil {
		t.Fatal(err)
	}
	if err := h.store.AddFileToAlbum(t.Context(), album.ID, file.ID); err != nil {
		t.Fatal(err)
	}
	code := publicMint(t, h, album.ID, owner.ID)
	for _, path := range []string{"/a/" + album.Slug, "/s/" + code + "/", "/s/" + code + "/view?open=hostile", "/f/hostile"} {
		_, body := h.newSession(t).get(path)
		if strings.Contains(body, "<img src=x") {
			t.Errorf("%s lets a description out of its attribute", path)
		}
		if items := readViewer(body).items; len(items) != 1 || items[0]["data-viewer-label"] != hostile {
			t.Errorf("%s changed the description: %v", path, items)
		}
	}
}

// The viewer is a labeled dialog whose every control has a name, with nothing
// inline for the policy to refuse.
func TestViewerDialogMarkup(t *testing.T) {
	data, err := fs.ReadFile(templatesFS, "templates/partials/photo_viewer.html")
	if err != nil {
		t.Fatal(err)
	}
	markup := string(data)
	if !strings.Contains(markup, `<dialog class="viewer" data-viewer-dialog aria-label="Photo viewer" tabindex="-1">`) {
		t.Error("the dialog is not labeled")
	}
	for _, button := range regexp.MustCompile(`<button[^>]*>`).FindAllString(markup, -1) {
		if !strings.Contains(button, `type="button"`) || !strings.Contains(button, `aria-label="`) {
			t.Errorf("%s has no type or name", button)
		}
	}
	if regexp.MustCompile(`\s(style|on[a-z]+)=|<style|<script>`).MatchString(markup) {
		t.Error("the viewer has an inline style, handler or script")
	}
	if strings.Count(markup, "<svg") != strings.Count(markup, `aria-hidden="true"`) {
		t.Error("an icon is read aloud")
	}
	script, err := fs.ReadFile(staticFS, "static/js/viewer.js")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`sendBeacon|XMLHttpRequest|localStorage|sessionStorage|method:\s*"`).Match(script) {
		t.Error("the viewer sends or keeps something about what is viewed")
	}
}
