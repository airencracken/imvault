// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"html"
	"image/color"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"imvault/internal/models"
	"imvault/internal/picturenet"
	"imvault/internal/pictures"
	"imvault/internal/store"
)

// allCards names every photo in a list, page after page. The row of photos
// above a search by name is not part of it.
func allCards(t *testing.T, s *session, path string) (ids []string) {
	t.Helper()
	at := path
	for range 20 {
		resp, page := s.get(at)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", at, resp.StatusCode)
		}
		for _, m := range cardID.FindAllStringSubmatch(page, -1) {
			ids = append(ids, m[1])
		}
		list := readViewer(page).list
		if list["data-viewer-next"] == "" {
			if list["data-viewer-total"] != strconv.Itoa(len(ids)) {
				t.Errorf("%s: %d photos, but it says %s", path, len(ids), list["data-viewer-total"])
			}
			return ids
		}
		at = "/recent" + list["data-viewer-next"]
	}
	t.Fatal("no end to", path)
	return nil
}

// A search on Shared finds exactly what fits among what the page lists to that
// person, whatever the mix of owners, levels, trash, expiry, removals and
// copies. A moderator, who may open any photo, is listed no more than others.
func TestSharedSearchKeepsToWhatThePageLists(t *testing.T) {
	h := newLibraryHarness(t, nil)
	reader := &colorReader{}
	h.srv.Pictures = reader
	members := []*models.User{h.seedUser("olive"), h.seedUser("ash"), h.seedUser("elm")}
	mod := h.seedUser("mo")
	if err := h.store.SetUserRole(t.Context(), mod.ID, models.RoleModerator); err != nil {
		t.Fatal(err)
	}
	viewers := append(slices.Clone(members), mod, h.provisionAdmin("boss"))
	rng := rand.New(rand.NewPCG(20261230, 7))
	const contents = 40
	red, faces := map[string]bool{}, map[string]bool{}
	for i := range contents {
		sha := fmt.Sprintf("content%02d", i)
		if err := h.store.EnsureBlob(t.Context(), sha, 64, "o-"+sha, "t-"+sha, "p-"+sha, ""); err != nil {
			t.Fatal(err)
		}
		red[sha], faces[sha] = rng.IntN(2) == 0, rng.IntN(2) == 0
	}
	type kept struct {
		sha   string
		named bool
		sees  func(viewer int64) bool
	}
	files := map[string]kept{}
	levels := []models.Visibility{models.VisibilityPrivate, models.VisibilityMembers, models.VisibilityPublic}
	now := time.Now().UTC()
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	for i := range 170 {
		f := kept{sha: fmt.Sprintf("content%02d", rng.IntN(contents)), named: rng.IntN(2) == 0}
		id, level, owner := fmt.Sprintf("mix%03d", i), levels[rng.IntN(3)], &members[rng.IntN(3)].ID
		if rng.IntN(12) == 0 { // uploaded without an account
			owner, level = nil, models.VisibilityPublic
		}
		file := &models.File{ID: id, UserID: owner, OriginalName: id + ".jpg", Ext: "jpg", Mime: "image/jpeg", Kind: models.KindImage,
			Size: 64, SHA256: f.sha, Visibility: level, CreatedAt: now.Add(-time.Duration(i) * time.Second)}
		where := rng.IntN(3)
		if f.named && where == 0 {
			file.OriginalName = "red-" + file.OriginalName
		} else if f.named && where == 1 {
			file.Description = "A RED thing"
		}
		fate := rng.IntN(9)
		switch fate {
		case 0:
			file.ExpiresAt = &past
		case 1:
			file.ExpiresAt = &future
		}
		if err := h.store.CreateFile(t.Context(), file); err != nil {
			t.Fatal(err)
		}
		if f.named && where == 2 {
			if _, err := h.store.AddTag(t.Context(), id, owner, "Red"); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		switch {
		case fate == 2 && owner != nil:
			err = h.store.TrashFile(t.Context(), id, *owner, now)
		case fate == 3: // removed by a moderator
			err = h.store.DeleteFile(t.Context(), id)
		}
		if err != nil {
			t.Fatal(err)
		}
		gone := fate == 0 || fate == 2 && owner != nil || fate == 3
		f.sees = func(viewer int64) bool {
			return !gone && (level != models.VisibilityPrivate || owner != nil && *owner == viewer)
		}
		files[id] = f
	}
	for i := range contents {
		sha := fmt.Sprintf("content%02d", i)
		sight := pictures.Sight{Meaning: make(picturenet.Meaning, picturenet.Size)}
		sight.Meaning[2] = 100
		if red[sha] {
			sight.Meaning[2], sight.Meaning[0] = 0, 100
		}
		if faces[sha] {
			sight.Faces = []picturenet.Face{{X: .1, Y: .1, Width: .2, Height: .2, Sure: .9}}
		}
		if err := h.store.SavePhotoSight(t.Context(), store.PreviewToMeasure{SHA256: sha, PreviewKey: "p-" + sha}, sight); err != nil {
			t.Fatal(err)
		}
	}
	for _, viewer := range viewers {
		s := h.sessionFor(t, viewer.ID)
		listed := map[string]bool{}
		for _, id := range walk(t, s, "/recent", false) {
			listed[id] = true
		}
		for query, fits := range map[string]func(kept) bool{
			"":                        func(kept) bool { return true },
			"?q=red":                  func(f kept) bool { return f.named },
			"?q=red&in=photo":         func(f kept) bool { return red[f.sha] },
			"?faces=1":                func(f kept) bool { return faces[f.sha] },
			"?q=red&faces=1":          func(f kept) bool { return f.named && faces[f.sha] },
			"?q=red&in=photo&faces=1": func(f kept) bool { return red[f.sha] && faces[f.sha] },
			"?q=mix0":                 nil,
			// Dates belong to the gallery: hidden camera dates must not be searchable.
			"?year=1999&month=01&sort=taken": func(kept) bool { return true },
		} {
			var want []string
			for id, f := range files {
				if f.sees(viewer.ID) && (fits == nil && strings.HasPrefix(id, "mix0") || fits != nil && fits(f)) {
					want = append(want, id)
				}
			}
			got := allCards(t, s, "/recent"+query)
			for _, id := range got {
				if !listed[id] {
					t.Errorf("%s: /recent%s finds %s, which the page does not list", viewer.Username, query, id)
				}
			}
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s: /recent%s lists %d, not %d\n%v\n%v", viewer.Username, query, len(got), len(want), got, want)
			}
		}
		// The row above the names, and its number, count no hidden photo.
		reds := 0
		for _, f := range files {
			if f.sees(viewer.ID) && red[f.sha] {
				reds++
			}
		}
		_, page := s.get("/recent?q=red")
		hint, _, _ := strings.Cut(page, `class="grid"`)
		if !strings.Contains(hint, fmt.Sprintf(`href="/recent?in=photo&amp;q=red">See all %d</a>`, reds)) {
			t.Errorf("%s: the row does not lead to all %d", viewer.Username, reds)
		}
		for _, m := range regexp.MustCompile(`href="/f/([a-z0-9]+)\?`).FindAllStringSubmatch(hint, -1) {
			if !listed[m[1]] || !red[files[m[1]].sha] {
				t.Errorf("%s: the row shows %s", viewer.Username, m[1])
			}
		}
	}

	// Without an account there is no search, and none is worked out.
	words := reader.words.Load()
	for _, path := range []string{"/recent", "/recent?q=red", "/recent?q=red&in=photo", "/recent?faces=1"} {
		resp, page := h.newSession(t).get(path)
		if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") || strings.Contains(page, "mix0") {
			t.Errorf("a guest got %s: %d", path, resp.StatusCode)
		}
	}
	if _, home := h.newSession(t).get("/"); strings.Contains(home, "library-search") {
		t.Error("the front page offers guests a search")
	}
	if reader.words.Load() != words {
		t.Error("a guest's search was worked out")
	}
}

// Paging, the photo pages and the ways back keep a search on Shared.
func TestSharedSearchIsKeptWhileBrowsing(t *testing.T) {
	l := newSearchLibrary(t)
	link := func(page, name string) string {
		t.Helper()
		m := regexp.MustCompile(`class="thumb" href="(/f/` + l.ids[name] + `\?[^"]*)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no link to %s", name)
		}
		return html.UnescapeString(m[1])
	}
	const list = "/recent?q=red&in=photo"
	page := l.page(t, l.olive, list)
	order := strings.Fields(l.cards(page))
	if got := sortedNames(strings.Join(order, " ")); got != "ash-members ash-public brick rose" {
		t.Fatal(got)
	}
	for i, name := range order {
		photo := l.page(t, l.olive, link(page, name))
		if want := `href="` + html.EscapeString(list+"#file-"+l.ids[name]) + `">Back to recent photos</a>`; !strings.Contains(photo, want) {
			t.Errorf("%s does not lead back to the search", name)
		}
		for rel, at := range map[string]int{"prev": i - 1, "next": i + 1} {
			m := regexp.MustCompile(`rel="` + rel + `"[^>]*href="([^"]*)"`).FindStringSubmatch(photo)
			if at < 0 || at >= len(order) {
				if m != nil {
					t.Errorf("%s has a %s photo", name, rel)
				}
				continue
			}
			if m == nil {
				t.Errorf("%s has no %s photo", name, rel)
				continue
			}
			to, err := url.Parse(html.UnescapeString(m[1]))
			if err != nil || to.Path != "/f/"+l.ids[order[at]] || to.Query().Get("return_to") != "/recent?in=photo&q=red#file-"+l.ids[order[at]] {
				t.Errorf("%s leads to %s, not %s", name, m[1], order[at])
			}
		}
	}
	// A forged list shows nobody's private photos beside one's own.
	forged := l.page(t, l.olive, "/f/"+l.ids["rose"]+"?return_to="+url.QueryEscape("/recent?q=red&in=photo&page=-3#file-"+l.ids["rose"]))
	if strings.Contains(forged, l.ids["ash-private"]) || strings.Contains(forged, l.ids["ash-trashed"]) {
		t.Error("a neighbor is hidden from this member")
	}
	for _, back := range []string{"/recent#file-other", "/recent/x#file-" + l.ids["rose"]} {
		if page := l.page(t, l.olive, "/f/"+l.ids["rose"]+"?return_to="+url.QueryEscape(back)); strings.Contains(page, "data-photo-navigation") {
			t.Errorf("%s was taken for the list", back)
		}
	}
	// Photos in the row above the names lead to all it stands for.
	hint := l.page(t, l.olive, "/recent?q=red")
	m := regexp.MustCompile(`<li><a href="(/f/` + l.ids["rose"] + `\?[^"]*)"`).FindStringSubmatch(hint)
	if m == nil {
		t.Fatal("the row lacks the rose")
	}
	if photo := l.page(t, l.olive, html.UnescapeString(m[1])); !strings.Contains(photo, `/recent?in=photo&amp;q=red#file-`+l.ids["rose"]) {
		t.Error("a photo in the row does not lead back to them all")
	}
}

// Someone new meets the box on both pages before anything else, with words
// that say which photos it searches, even in an empty library.
func TestBothPagesSayWhatTheirSearchSearches(t *testing.T) {
	h := newLibraryHarness(t, nil)
	h.srv.Pictures = &colorReader{}
	s := h.sessionFor(t, h.seedUser("newcomer").ID)
	if resp, _ := s.get("/"); resp.Header.Get("Location") != "/recent" {
		t.Fatal("signing in leads elsewhere", resp.Header.Get("Location"))
	}
	for path, want := range map[string]struct{ label, empty string }{
		"/recent":  {"Search shared photos", "Nothing has been shared yet."},
		"/gallery": {"Search your gallery", "You have not uploaded anything yet."},
	} {
		_, page := s.get(path)
		main := page[strings.Index(page, "<h1>"):]
		box := strings.Index(main, `<label class="search-label" for="library-search">`+want.label+`</label>`)
		if box < 0 || box > strings.Index(main, want.empty) || !strings.Contains(main, `<form class="library-filters stack" method="get" action="`+path+`" role="search">`) {
			t.Errorf("%s has no labeled search above its photos", path)
		}
		if strings.Count(page, `id="library-search"`) != 1 || !strings.Contains(main, `placeholder="Try “beach”, a name or a tag"`) || strings.Contains(main, "Clear search") || strings.Contains(main, `type="checkbox"`) || strings.Contains(main, "with a face") {
			t.Errorf("%s: the box is not whole", path)
		}
		if _, page := s.get(path + "?q=%22%3E%3Cb%3E"); !strings.Contains(page, `value="&#34;&gt;&lt;b&gt;"`) || strings.Contains(page, `"><b>`) || strings.Count(page, "Nothing found for “&#34;&gt;&lt;b&gt;”. Try other words.") != 1 || strings.Contains(page, "best guess") || strings.Contains(page, "by name, description") {
			t.Errorf("%s: a search is not escaped or not explained", path)
		}
	}
	if _, page := s.get("/recent?q=x"); !strings.Contains(page, `href="/recent">Clear search</a>`) {
		t.Error("nothing clears the search")
	}
	const intro = "What everybody here has shared"
	if _, all := s.get("/recent"); !strings.Contains(all, intro) {
		t.Error("Shared does not say what it lists")
	}
	if _, found := s.get("/recent?q=x"); strings.Contains(found, intro) {
		t.Error("a search is introduced as everything shared")
	}
}

// With photo search off, Shared still searches names.
func TestSharedSearchWithoutPhotoSearch(t *testing.T) {
	l := newSearchLibrary(t)
	if err := l.h.store.SetPhotoSearch(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/recent", "/recent?q=red", "/recent?q=red&in=photo&faces=1"} {
		page := l.page(t, l.olive, path)
		for _, gone := range []string{"with a face", "found-in-photos", `name="in"`, `name="faces"`, "Imvault can be wrong"} {
			if strings.Contains(page, gone) {
				t.Errorf("%s still has %q", path, gone)
			}
		}
		if !strings.Contains(page, `placeholder="Name, description, tag or ID"`) {
			t.Errorf("%s suggests what it cannot find", path)
		}
		if got := l.cards(page); path != "/recent" && got != "red-named-sky" {
			t.Errorf("%s lists %q", path, got)
		}
	}
}

// When nothing fits well, the page says that these only came closest.
func TestTheClosestPhotosAreMarked(t *testing.T) {
	l := newSearchLibrary(t)
	for _, path := range []string{"/recent", "/gallery"} {
		page := l.page(t, l.olive, path+"?q=faint+red&in=photo")
		if got := strings.Fields(l.cards(page)); len(got) != 2 || !strings.Contains(page, "No photo clearly looks like “faint red”. These come closest, and may not fit.") || strings.Contains(page, "best guess first") {
			t.Errorf("%s shows %v without saying they are guesses", path, got)
		}
		if page := l.page(t, l.olive, path+"?q=faint+red"); !strings.Contains(page, "These come closest, and may not fit.") || strings.Contains(page, "best guess first") {
			t.Errorf("%s: the same photos are not marked when no name matches", path)
		}
		if page := l.page(t, l.olive, path+"?q=red&in=photo"); strings.Contains(page, "come closest") || !strings.Contains(page, "best guess first") {
			t.Errorf("%s: photos that fit are called guesses", path)
		}
	}
	if _, err := l.h.store.DB().ExecContext(t.Context(), "UPDATE files SET description='faint red' WHERE id=?", l.ids["lawn"]); err != nil {
		t.Fatal(err)
	}
	if page := l.page(t, l.olive, "/gallery?q=faint+red"); !strings.Contains(page, "Closest to “faint red”, but may not fit") || strings.Contains(page, "Photos that look like") || l.cards(page) != "lawn" {
		t.Error("the row above the names does not say so")
	}
}

// Shared says that more may turn up when a photo it lists was not looked at,
// and never because of one it does not list.
func TestSharedSaysWhenItsPhotosWait(t *testing.T) {
	l := newSearchLibrary(t)
	const waiting = "so more may turn up later"
	add := func(level string, shade uint8) {
		t.Helper()
		if resp, _ := l.ash.upload(map[string]string{"visibility": level}, []uploadFile{{name: level + ".jpg", data: colored(t, color.RGBA{200, shade, 0, 255}, false)}}); resp.StatusCode != http.StatusOK {
			t.Fatal("upload", resp.StatusCode)
		}
	}
	add("private", 90)
	if page := l.page(t, l.olive, "/recent?q=red&in=photo"); strings.Contains(page, waiting) {
		t.Error("the page tells of a hidden photo")
	}
	add("members", 95)
	if page := l.page(t, l.olive, "/recent?q=red&in=photo"); !strings.Contains(page, "Some photos haven") || !strings.Contains(page, waiting) {
		t.Error("the page does not say that a photo waits")
	}
}

// What was found in photos is the list when no name matches, and a row above
// it when some do. Nobody has to choose where to search.
func TestOneSearchCoversNamesAndPhotos(t *testing.T) {
	l := newSearchLibrary(t)
	for _, c := range []struct{ path, list, says, not string }{
		// Only photos match: they are the list, and nothing sounds like failure.
		{"/gallery?q=green", "lawn", "1 photo looks like “green”, best guess first.", "by name"},
		{"/recent?q=green", "lawn", "1 photo looks like “green”, best guess first.", "Nothing"},
		{"/gallery?q=green&page=7", "lawn", "1 photo looks like", "found-in-photos"},
		// Only a name matches.
		{"/gallery?q=lawn", "lawn", "1 match for “lawn” by name, description, tag or ID.", "found-in-photos"},
		// Both do.
		{"/gallery?q=red", "red-named-sky", `id="found-in-photos">Photos that look like “red”</h2>`, "best guess first"},
		{"/gallery?q=red", "red-named-sky", `>1 match for “red” by name, description, tag or ID</h2>`, "Nothing"},
		// An address that asks for photos still gets only those, and a way to the rest.
		{"/gallery?q=red&in=photo", "brick rose", `href="/gallery?q=red">Also show 1 by name</a>`, "found-in-photos"},
		{"/gallery?q=green&in=photo", "lawn", "1 photo looks like", "Also show"},
		{"/gallery?q=red&in=photo&faces=1", "brick", `href="/gallery?faces=1&amp;q=red">Also show 1 by name</a>`, "found-in-photos"},
		// Neither does.
		{"/gallery?q=purple", "", "Nothing found for “purple”. Try other words.", "by name, description"},
		{"/gallery?q=purple&in=photo", "", "Nothing found for “purple”. Try other words.", "by name, description"},
		{"/gallery?q=lawn&faces=1", "", "Nothing found for “lawn” with these filters.", "by name, description"},
		{"/gallery?q=lawn&year=1999", "", "Nothing found for “lawn” with these filters.", "by name, description"},
		{"/gallery?year=1999", "", "No photos or clips match these filters.", "Nothing found"},
		// A net that fails takes nothing from the search by name.
		{"/gallery?q=broken", "", "Nothing found for “broken”.", "found-in-photos"},
	} {
		page := l.page(t, l.olive, c.path)
		_, main, _ := strings.Cut(page, "<h1>")
		if got := sortedNames(l.cards(main)); got != c.list || !strings.Contains(main, c.says) || strings.Contains(main, c.not) {
			t.Errorf("%s lists %q, or lacks %q, or has %q", c.path, got, c.says, c.not)
		}
		if strings.Contains(c.path, "q=") && !strings.Contains(main, `href="/`+c.path[1:strings.Index(c.path, "?")]+`">Clear search</a>`) {
			t.Errorf("%s cannot be cleared", c.path)
		}
	}
	// A photo in such a list keeps it for the photos beside it.
	if page := l.page(t, l.olive, "/gallery?q=green"); !strings.Contains(page, "?from=gallery&amp;in=photo&amp;q=green") {
		t.Error("the photos found lose the search")
	}
}

// The face filter is offered where it leaves something, says when it is on,
// and is kept by the next search.
func TestTheFaceFilterIsOfferedWhereItHelps(t *testing.T) {
	l := newSearchLibrary(t)
	const offer, on = `">Only with a face</a>`, `">With or without a face</a>`
	for path, want := range map[string]string{
		"/recent":                        `href="/recent?faces=1` + offer,
		"/gallery":                       `href="/gallery?faces=1` + offer,
		"/gallery?q=red&sort=taken":      `href="/gallery?faces=1&amp;q=red&amp;sort=taken` + offer,
		"/gallery?q=red&in=photo":        `href="/gallery?faces=1&amp;in=photo&amp;q=red` + offer,
		"/gallery?q=green":               "",
		"/gallery?q=lawn":                "",
		"/gallery?q=purple":              "",
		"/gallery?faces=1":               `href="/gallery` + on,
		"/recent?q=red&in=photo&faces=1": `href="/recent?in=photo&amp;q=red` + on,
		"/gallery?q=purple&faces=1":      `href="/gallery?q=purple` + on,
	} {
		page := l.page(t, l.olive, path)
		if want == "" && (strings.Contains(page, offer) || strings.Contains(page, on)) || !strings.Contains(page, want) {
			t.Errorf("%s: the filter is not as expected", path)
		}
		active := strings.Contains(path, "faces=1")
		_, form, _ := strings.Cut(page, `role="search">`)
		form, _, _ = strings.Cut(form, "</form>")
		if strings.Contains(form, `<input type="hidden" name="faces" value="1">`) != active || strings.Contains(page, "Only photos a face was found in.") != active {
			t.Errorf("%s: the filter does not say or keep that it is on", path)
		}
	}
	// Ash has a photo with a face, but not one that others may know of.
	if _, err := l.h.store.DB().ExecContext(t.Context(), "DELETE FROM photo_faces WHERE sha256 IN (SELECT sha256 FROM files WHERE user_id=?)", l.oliveID); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(l.page(t, l.olive, "/recent"), offer) || !strings.Contains(l.page(t, l.ash, "/recent"), offer) {
		t.Error("the filter tells of a hidden photo, or is missing")
	}
}

// Looking for a file by its name or ID does not bring up photos that are a
// little like nonsense.
func TestAFileNameIsNotSearchedInPhotos(t *testing.T) {
	for text, want := range map[string]bool{
		"IMG_3027.jpg": true, "IMG_3027": true, "holiday.jpeg": true, "DSC01234": true, "k3v9x2ab": true, "my IMG_1": true, "a.PNG": true,
		"dog on a beach": false, "": false, "sunset 2019": false, "3d": false, "2 dogs": false, "St. James": false, "red.": false, "mp3": false, "blåbær": false,
	} {
		if namesAFile(text) != want {
			t.Errorf("%q: %t", text, !want)
		}
	}
	l := newSearchLibrary(t)
	words := l.reader.words.Load()
	for path, want := range map[string]string{"/gallery?q=rose.jpg": "rose", "/gallery?q=red_1234.jpg": "", "/recent?q=" + l.ids["brick"] + "_": ""} {
		if page := l.page(t, l.olive, path); l.cards(page) != want || strings.Contains(page, "found-in-photos") {
			t.Errorf("%s lists %q", path, l.cards(page))
		}
	}
	if l.reader.words.Load() != words {
		t.Error("a file name was read as words")
	}
	if got := sortedNames(l.cards(l.page(t, l.olive, "/gallery?q=red_1234.jpg&in=photo"))); got != "brick rose" {
		t.Errorf("an address that asks for photos finds %q", got)
	}
}
