// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"imvault/internal/models"
	"imvault/internal/picturenet"
	"imvault/internal/pictures"
)

// colorReader stands in for the nets: a photo shows its color, and words name
// colors. Photos with a white corner have a face.
type colorReader struct {
	looks atomic.Int64
	words atomic.Int64
	fail  func() error
}

var colorWords = []string{"red", "green", "blue"}

func (c *colorReader) Words(text string) (pictures.Wanted, error) {
	c.words.Add(1)
	switch text {
	case "broken":
		return pictures.Wanted{}, errors.New("the net is broken")
	case "?":
		return pictures.Wanted{}, picturenet.ErrNoResult
	}
	m := make(picturenet.Meaning, picturenet.Size)
	m[9] = 1
	for i, word := range colorWords {
		if strings.Contains(text, word) {
			m[i] = 100
		}
	}
	if strings.Contains(text, "faint") { // nothing fits well
		return pictures.Wanted{Meaning: m, Sure: 2, Near: 0.5, Few: 2}, nil
	}
	if text == "man" { // a face helps
		return pictures.Wanted{Meaning: m, Sure: 0.5, Near: 0.5, FaceHelp: 0.1, Faces: 1}, nil
	}
	return pictures.Wanted{Meaning: m, Sure: 0.5, Near: 0.5}, nil
}

func (c *colorReader) Look(ctx context.Context, preview []byte) (pictures.Sight, error) {
	c.looks.Add(1)
	if c.fail != nil {
		if err := c.fail(); err != nil {
			return pictures.Sight{}, err
		}
	}
	img, _, err := image.Decode(bytes.NewReader(preview))
	if err != nil {
		return pictures.Sight{}, fmt.Errorf("%w: %w", pictures.ErrUnreadable, err)
	}
	r, g, b, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA()
	sight := pictures.Sight{Meaning: make(picturenet.Meaning, picturenet.Size)}
	for i, v := range []uint32{r, g, b} {
		sight.Meaning[i] = int8(v >> 9)
	}
	if corner, _, _, _ := img.At(1, 1).RGBA(); corner > 0xf000 {
		sight.Faces = []picturenet.Face{{X: .1, Y: .1, Width: .2, Height: .2, Sure: .9}}
	}
	return sight, ctx.Err()
}

// colored is a photo of one color; no two shades are the same file.
func colored(t *testing.T, c color.RGBA, face bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 120, 90))
	for y := range 90 {
		for x := range 120 {
			img.SetRGBA(x, y, c)
			if face && x < 20 && y < 20 {
				img.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
			}
		}
	}
	return jpegOf(t, img, 95)
}

type searchLibrary struct {
	h                 *harness
	reader            *colorReader
	admin, olive, ash *session
	oliveID, ashID    int64
	ids               map[string]string
}

// sortedNames puts names in order where the page's order says nothing.
func sortedNames(names string) string {
	list := strings.Fields(names)
	slices.Sort(list)
	return strings.Join(list, " ")
}

func onward(time.Duration) bool { return true }

func (l *searchLibrary) look(t *testing.T) int {
	t.Helper()
	n, err := l.h.srv.lookAtPhotos(t.Context(), onward)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// newSearchLibrary has photos of two members at every level of sharing.
func newSearchLibrary(t *testing.T) *searchLibrary {
	t.Helper()
	h := newLibraryHarness(t, nil)
	l := &searchLibrary{h: h, reader: &colorReader{}, ids: map[string]string{}}
	h.srv.Pictures = l.reader
	l.admin = h.sessionFor(t, h.provisionAdmin("boss").ID)
	l.oliveID, l.ashID = h.seedUser("olive").ID, h.seedUser("ash").ID
	l.olive, l.ash = h.sessionFor(t, l.oliveID), h.sessionFor(t, l.ashID)
	for i, p := range []struct {
		who         *session
		name, level string
		color       color.RGBA
		face        bool
	}{
		{l.olive, "rose", "private", color.RGBA{220, 0, 0, 255}, false},
		{l.olive, "brick", "private", color.RGBA{200, 40, 0, 255}, true},
		{l.olive, "lawn", "private", color.RGBA{0, 200, 0, 255}, false},
		{l.olive, "red-named-sky", "private", color.RGBA{0, 0, 210, 255}, true},
		{l.ash, "ash-private", "private", color.RGBA{230, 0, 10, 255}, true},
		{l.ash, "ash-members", "members", color.RGBA{230, 10, 0, 255}, false},
		{l.ash, "ash-public", "public", color.RGBA{210, 0, 20, 255}, false},
		{l.ash, "ash-trashed", "public", color.RGBA{215, 5, 0, 255}, false},
	} {
		resp, body := p.who.upload(map[string]string{"visibility": p.level}, []uploadFile{{name: p.name + ".jpg", data: colored(t, p.color, p.face)}})
		if resp.StatusCode != http.StatusOK {
			t.Fatal("upload", i, resp.StatusCode, body)
		}
		var id string
		if err := h.store.DB().QueryRowContext(t.Context(), "SELECT id FROM files WHERE original_name=?", p.name+".jpg").Scan(&id); err != nil {
			t.Fatal(err)
		}
		l.ids[p.name] = id
	}
	if n := l.look(t); n != len(l.ids) {
		t.Fatal("looked at", n)
	}
	if err := h.store.TrashFile(t.Context(), l.ids["ash-trashed"], l.ashID, time.Now()); err != nil {
		t.Fatal(err)
	}
	return l
}

var cardID = regexp.MustCompile(`id="file-([^"]+)"`)

// cards names the photos in a page's grid, in order.
func (l *searchLibrary) cards(page string) string {
	var out []string
	for _, m := range cardID.FindAllStringSubmatch(page, -1) {
		out = append(out, l.name(m[1]))
	}
	return strings.Join(out, " ")
}

func (l *searchLibrary) name(id string) string {
	for name, other := range l.ids {
		if id == other {
			return name
		}
	}
	return "unknown:" + id
}

func (l *searchLibrary) page(t *testing.T, who *session, path string) string {
	t.Helper()
	resp, page := who.get(path)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: %d\n%s", path, resp.StatusCode, page)
	}
	return page
}

func TestSearchingWhatPhotosShow(t *testing.T) {
	l := newSearchLibrary(t)
	for path, want := range map[string]string{
		"/gallery?q=red&in=photo":              "rose brick",
		"/gallery?q=red&in=photo&faces=1":      "brick",
		"/gallery?q=green&in=photo":            "lawn",
		"/gallery?q=purple&in=photo":           "",
		"/gallery?q=%3F&in=photo":              "", // no words to go by
		"/gallery?q=red":                       "red-named-sky",
		"/gallery?q=rose":                      "rose",
		"/gallery?faces=1":                     "brick red-named-sky",
		"/gallery?in=photo":                    "brick lawn red-named-sky rose", // nothing was searched
		"/gallery?q=+&in=photo":                "brick lawn red-named-sky rose",
		"/gallery?in=elsewhere&faces=yes":      "brick lawn red-named-sky rose",
		"/gallery?q=red&in=photo&sort=taken":   "brick rose",
		"/gallery?q=red&in=photo&year=unknown": "rose brick",
		"/gallery?q=red&in=photo&year=1999":    "",
	} {
		got := l.cards(l.page(t, l.olive, path))
		if !strings.Contains(path, "q=red&in=photo") || strings.Contains(path, "taken") {
			got = sortedNames(got) // uploaded in the same second
		}
		if got != want {
			t.Errorf("%s lists %q, not %q", path, got, want)
		}
	}

	// A search by name keeps its results and shows what is in photos above.
	page := l.page(t, l.olive, "/gallery?q=red")
	hint, _, _ := strings.Cut(page, `class="grid"`)
	if !strings.Contains(hint, `href="/f/`+l.ids["rose"]+`?from=gallery&amp;in=photo&amp;q=red"`) || !strings.Contains(hint, `href="/gallery?in=photo&amp;q=red">See all 2</a>`) ||
		strings.Contains(hint, l.ids["lawn"]) || strings.Contains(hint, l.ids["ash-public"]) {
		t.Errorf("the hint is wrong\n%s", hint)
	}
	if page := l.page(t, l.olive, "/gallery?q=green"); !strings.Contains(page, "See all 1") || !strings.Contains(page, "Nothing matches by name, description, tag or ID.") {
		t.Error("a search found only in photos should say so")
	}
	// The hint is an extra: without it the search by name still works.
	if page := l.page(t, l.olive, "/gallery?q=broken"); strings.Contains(page, "See all") {
		t.Error("a hint without a net")
	}
	if resp, _ := l.olive.get("/gallery?q=broken&in=photo"); resp.StatusCode != http.StatusInternalServerError {
		t.Error("a broken net", resp.StatusCode)
	}

	// Filters stay through the form, the photo page and bulk changes.
	page = l.page(t, l.olive, "/gallery?q=red&in=photo&faces=1")
	for _, want := range []string{`name="in" value="photo" checked`, `name="faces" value="1" checked`, `<input type="hidden" name="in" value="photo"><input type="hidden" name="faces" value="1">`, "Best match", "Imvault can be wrong"} {
		if !strings.Contains(page, want) {
			t.Errorf("the gallery lacks %q", want)
		}
	}
	page = l.page(t, l.olive, "/f/"+l.ids["rose"]+"?from=gallery&q=red&in=photo")
	if !strings.Contains(page, `rel="next"`) || !strings.Contains(page, "/f/"+l.ids["brick"]+"?from=gallery&amp;in=photo&amp;q=red") || !strings.Contains(page, "/gallery?in=photo&amp;q=red#file-"+l.ids["rose"]) {
		t.Error("the photo page lost the search")
	}
	for _, path := range []string{"/gallery/tags", "/gallery/visibility"} {
		resp, _ := l.olive.post(path, url.Values{"files": {l.ids["rose"]}, "tags": {"flower"}, "visibility": {"private"}, "q": {"red"}, "in": {"photo"}, "faces": {"1"}})
		if to := resp.Header.Get("Location"); !strings.Contains(to, "in=photo") || !strings.Contains(to, "faces=1") || !strings.Contains(to, "q=red") {
			t.Errorf("%s leads to %q", path, to)
		}
	}
}

// Nobody finds a photo they could not open.
func TestSimilarPhotosKeepToWhatAMemberMaySee(t *testing.T) {
	l := newSearchLibrary(t)
	similar := func(name string) string { return "/f/" + l.ids[name] + "/similar" }
	sorted := func(page string) string { return sortedNames(l.cards(page)) }
	for _, c := range []struct {
		who        *session
		name, want string
	}{
		{l.olive, "rose", "ash-members ash-public brick"},
		{l.olive, "ash-public", "ash-members brick rose"},
		{l.olive, "lawn", ""},
		{l.ash, "ash-private", "ash-members ash-public"},
		{l.ash, "ash-members", "ash-private ash-public"},
		{l.admin, "ash-public", "ash-members"},
		// An administrator may open any photo, but is shown nothing more.
		{l.admin, "brick", "ash-members ash-public"},
	} {
		page := l.page(t, c.who, similar(c.name))
		if got := sorted(page); got != c.want {
			t.Errorf("like %s: %q, not %q", c.name, got, c.want)
		}
		if c.who != l.ash && (strings.Contains(page, l.ids["ash-private"]) || strings.Contains(page, l.ids["ash-trashed"])) {
			t.Errorf("like %s names a hidden photo", c.name)
		}
	}
	for name, who := range map[string]*session{"ash-private": l.olive, "rose": l.ash, "ash-trashed": l.ash} {
		if resp, _ := who.get(similar(name)); resp.StatusCode != http.StatusNotFound {
			t.Errorf("like %s: %d", name, resp.StatusCode)
		}
	}
	if resp, _ := l.olive.get("/f/nope/similar"); resp.StatusCode != http.StatusNotFound {
		t.Error("like nothing", resp.StatusCode)
	}

	// A guest sees a public photo, but not what is like it.
	guest := l.h.newSession(t)
	resp, page := guest.get("/f/" + l.ids["ash-public"])
	if resp.StatusCode != http.StatusOK || strings.Contains(page, "/similar") {
		t.Error("a guest is offered similar photos", resp.StatusCode)
	}
	if resp, _ := guest.get(similar("ash-public")); resp.StatusCode != http.StatusSeeOther {
		t.Error("a guest got similar photos", resp.StatusCode)
	}

	// Sharing changes take effect at once, with nothing looked at again.
	if err := l.h.store.SetFileVisibility(t.Context(), l.ids["ash-members"], models.VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if err := l.h.store.TrashFile(t.Context(), l.ids["brick"], l.oliveID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := sorted(l.page(t, l.olive, similar("rose"))); got != "ash-public" {
		t.Errorf("after hiding one and trashing one: %q", got)
	}
	if got := l.cards(l.page(t, l.olive, "/gallery?q=red&in=photo")); got != "rose" {
		t.Errorf("the search still finds %q", got)
	}

	// The page leads there and a photo leads back.
	if page := l.page(t, l.olive, "/f/"+l.ids["rose"]); !strings.Contains(page, `href="`+similar("rose")+`">More like this</a>`) {
		t.Error("the photo page has no link")
	}
	_, rest, _ := strings.Cut(l.page(t, l.olive, similar("rose")), `<a class="thumb" href="`)
	link, _, _ := strings.Cut(rest, `"`)
	if page := l.page(t, l.olive, strings.ReplaceAll(link, "&amp;", "&")); !strings.Contains(page, "Back to similar photos") {
		t.Error("the photo does not lead back", link)
	}
}

// A share link shows its album and nothing learned from the photos in it.
func TestShareLinksOfferNoPhotoSearch(t *testing.T) {
	l := newSearchLibrary(t)
	guest := l.h.newSession(t)
	for path, status := range map[string]int{"/gallery?q=red&in=photo": http.StatusSeeOther, "/f/" + l.ids["rose"] + "/similar": http.StatusSeeOther} {
		if resp, page := guest.get(path); resp.StatusCode != status || strings.Contains(page, l.ids["rose"]+"/raw") {
			t.Errorf("%s: a guest got %d", path, resp.StatusCode)
		}
	}
	templates := []string{"shared_album", "slideshow", "home", "tag", "album"}
	for _, name := range templates {
		raw, err := templatesFS.ReadFile("templates/pages/" + name + ".html")
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte("similar")) || bytes.Contains(raw, []byte(".Photos.")) {
			t.Errorf("%s mentions photo search", name)
		}
	}
	// The search other apps use answers as it did: by name only.
	resp, body := l.olive.get("/api/v1/search?q=green")
	if resp.StatusCode == http.StatusOK && strings.Contains(body, l.ids["lawn"]) {
		t.Error("the API search changed")
	}
}

func TestAnAdministratorCanTurnPhotoSearchOff(t *testing.T) {
	l := newSearchLibrary(t)
	const action = "/admin/settings/photo-search"
	stored := func() (n int) {
		t.Helper()
		if err := l.h.store.DB().QueryRowContext(t.Context(), "SELECT (SELECT count(*) FROM photo_sights)+(SELECT count(*) FROM photo_faces)").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := stored()
	page := l.page(t, l.admin, "/admin/settings")
	for _, want := range []string{"<strong>On.</strong> Photos looked at: 8. Waiting: 0.", "Nothing leaves this server", "deletes everything learned from photos", `name="photo_search" value="off"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the settings lack %q", want)
		}
	}
	if resp, _ := l.olive.post(action, url.Values{"photo_search": {"off"}}); resp.StatusCode == http.StatusSeeOther && !strings.Contains(resp.Header.Get("Location"), "login") {
		t.Error("a member used the switch", resp.StatusCode)
	}
	for _, form := range []url.Values{{}, {"photo_search": {""}}, {"photo_search": {"1"}}, {"photo_search": {"OFF"}}} {
		if resp, _ := l.admin.post(action, form); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%v: %d", form, resp.StatusCode)
		}
	}
	if stored() != before {
		t.Fatal("something was deleted without the switch")
	}

	if resp, _ := l.admin.post(action, url.Values{"photo_search": {"off"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatal("off", resp.StatusCode)
	}
	if stored() != 0 {
		t.Fatal("still stored", stored())
	}
	looks := l.reader.looks.Load()
	if resp, _ := l.olive.upload(map[string]string{}, []uploadFile{{name: "new.jpg", data: colored(t, color.RGBA{9, 9, 9, 255}, false)}}); resp.StatusCode != http.StatusOK {
		t.Fatal("upload", resp.StatusCode)
	}
	if n := l.look(t); n != 0 || l.reader.looks.Load() != looks {
		t.Error("photos are still looked at", n)
	}
	for _, path := range []string{"/gallery", "/gallery?q=red", "/gallery?q=red&in=photo&faces=1", "/f/" + l.ids["rose"]} {
		page := l.page(t, l.olive, path)
		for _, gone := range []string{"photo-filters", "found-in-photos", "/similar", `name="in"`, `name="faces"`, "Imvault can be wrong"} {
			if strings.Contains(page, gone) {
				t.Errorf("%s still has %q", path, gone)
			}
		}
	}
	if got := l.cards(l.page(t, l.olive, "/gallery?q=red&in=photo&faces=1")); got != "red-named-sky" {
		t.Errorf("an old address lists %q", got)
	}
	if resp, _ := l.olive.get("/f/" + l.ids["rose"] + "/similar"); resp.StatusCode != http.StatusNotFound {
		t.Error("similar photos", resp.StatusCode)
	}
	if page := l.page(t, l.admin, "/admin/settings"); !strings.Contains(page, "<strong>Off.</strong>") || !strings.Contains(page, `name="photo_search" value="on"`) {
		t.Error("the settings do not say it is off")
	}

	for l.h.srv.newUpload() { // forget the uploads above
	}
	if resp, _ := l.admin.post(action, url.Values{"photo_search": {"on"}}); resp.StatusCode != http.StatusSeeOther || !l.h.srv.newUpload() {
		t.Fatal("turning it on did not start the work", resp.StatusCode)
	}
	if page := l.page(t, l.olive, "/gallery?faces=1"); !strings.Contains(page, "haven&#39;t been looked at yet") && !strings.Contains(page, "haven't been looked at yet") {
		t.Error("the gallery does not say that photos are waiting")
	}
	if n := l.look(t); n != 8 { // all but the one in Trash
		t.Error("looked again at", n)
	}
}

// A server without the nets has none of it.
func TestAServerWithoutNetsHasNoPhotoSearch(t *testing.T) {
	h := newLibraryHarness(t, nil)
	admin := h.sessionFor(t, h.provisionAdmin("boss").ID)
	if _, page := admin.get("/admin/settings"); strings.Contains(page, "photo-search") {
		t.Error("the settings offer it")
	}
	if _, page := admin.get("/gallery?q=x&in=photo"); strings.Contains(page, "photo-filters") {
		t.Error("the gallery offers it")
	}
	h.srv.lookLoop(t.Context()) // returns at once
}

func TestUploadsDoNotWaitForPhotoSearch(t *testing.T) {
	h := newLibraryHarness(t, nil)
	started, release := make(chan bool, 1), make(chan bool)
	reader := &colorReader{fail: func() error { started <- true; <-release; return nil }}
	h.srv.Pictures = reader
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan bool)
	go func() { h.srv.lookLoop(ctx); close(stopped) }()
	olive := h.sessionFor(t, h.seedUser("olive").ID)
	for i := range 3 { // the later ones are stored while the first is looked at
		if resp, body := olive.upload(map[string]string{}, []uploadFile{{name: "a.jpg", data: colored(t, color.RGBA{uint8(40 * i), 0, 0, 255}, false)}}); resp.StatusCode != http.StatusOK {
			t.Fatal("upload", resp.StatusCode, body)
		}
		if i == 0 {
			select {
			case <-started:
			case <-time.After(20 * time.Second):
				t.Fatal("the upload was not looked at")
			}
		}
	}
	close(release)
	go func() {
		for range started { //nolint:revive // let the rest through
		}
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		seen, waiting, err := h.store.PhotoSearchProgress(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if seen == 3 && waiting == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("seen", seen, "waiting", waiting)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-stopped
	close(started)
}

// A failure leaves photos for the next round; a photo that cannot be read is
// tried once; a stop keeps what was done.
func TestLookingAtPhotosSurvivesTrouble(t *testing.T) {
	l := newSearchLibrary(t)
	restart := func() {
		t.Helper()
		if _, err := l.h.store.DB().ExecContext(t.Context(), "DELETE FROM photo_sights"); err != nil {
			t.Fatal(err)
		}
		l.reader.looks.Store(0)
	}

	restart()
	l.reader.fail = func() error { return errors.New("no memory") }
	if n, err := l.h.srv.lookAtPhotos(t.Context(), onward); err == nil || n != 0 || l.reader.looks.Load() != maxMeasureFailures {
		t.Fatal("when everything fails", n, l.reader.looks.Load(), err)
	}

	l.reader.looks.Store(0)
	l.reader.fail = func() error {
		if l.reader.looks.Load() == 2 {
			return errors.New("only this one")
		}
		return nil
	}
	if n, err := l.h.srv.lookAtPhotos(t.Context(), onward); err == nil || n != 6 || l.reader.looks.Load() != 7 {
		t.Fatal("when one fails", n, l.reader.looks.Load(), err)
	}
	l.reader.fail = nil
	if n := l.look(t); n != 1 {
		t.Fatal("the next round looked at", n)
	}

	restart()
	stopAfter := 3
	if n, _ := l.h.srv.lookAtPhotos(t.Context(), func(time.Duration) bool { stopAfter--; return stopAfter > 0 }); n != 3 {
		t.Fatal("before the stop", n)
	}
	if n := l.look(t); n != 4 {
		t.Fatal("after the restart", n)
	}

	restart()
	switched := false
	if n, err := l.h.srv.lookAtPhotos(t.Context(), func(time.Duration) bool {
		if !switched {
			switched = true
			if err := l.h.store.SetPhotoSearch(t.Context(), false); err != nil {
				t.Error(err)
			}
		}
		return true
	}); err != nil || n != 1 || l.reader.looks.Load() != 1 {
		t.Fatal("after switching off", n, l.reader.looks.Load(), err)
	}
	if err := l.h.store.SetPhotoSearch(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	restart()
	l.reader.fail = func() error { return fmt.Errorf("%w: torn", pictures.ErrUnreadable) }
	if n := l.look(t); n != 7 {
		t.Fatal("unreadable photos", n)
	}
	if n := l.look(t); n != 0 {
		t.Fatal("tried again", n)
	}
	if page := l.page(t, l.olive, "/f/"+l.ids["rose"]); strings.Contains(page, "/similar") {
		t.Error("offers photos like one that could not be read")
	}
	if page := l.page(t, l.olive, "/f/"+l.ids["rose"]+"/similar"); !strings.Contains(page, "couldn't read it") && !strings.Contains(page, "couldn&#39;t read it") {
		t.Error("does not say that the photo could not be read")
	}
}

// Failures here and there do not end a round; only a run of them does.
func TestScatteredFailuresDoNotStopTheWork(t *testing.T) {
	h := newLibraryHarness(t, nil)
	reader := &colorReader{}
	reader.fail = func() error {
		if reader.looks.Load()%2 == 0 {
			return errors.New("now and then")
		}
		return nil
	}
	h.srv.Pictures = reader
	olive := h.sessionFor(t, h.seedUser("olive").ID)
	const photos = 2*maxMeasureFailures + 2
	var files []uploadFile
	for i := range photos {
		files = append(files, uploadFile{name: fmt.Sprintf("%d.jpg", i), data: colored(t, color.RGBA{uint8(20 * i), 0, 0, 255}, false)})
	}
	if resp, body := olive.upload(map[string]string{}, files); resp.StatusCode != http.StatusOK {
		t.Fatal("upload", resp.StatusCode, body)
	}
	if n, err := h.srv.lookAtPhotos(t.Context(), onward); err == nil || n != photos/2 || reader.looks.Load() != photos {
		t.Fatal("looked at", n, "in", reader.looks.Load(), "tries:", err)
	}
}

// Whatever a visitor types, the gallery answers.
func TestOddPhotoSearches(t *testing.T) {
	l := newSearchLibrary(t)
	for _, q := range []string{"%", "_", "'; DROP TABLE photo_sights; --", strings.Repeat("red ", 3000), "\x00", "\xff\xfe", "<script>alert(1)</script>", "\u202e"} {
		for _, in := range []string{"photo", "", "PHOTO", "photo&in=x"} {
			resp, page := l.olive.get("/gallery?q=" + url.QueryEscape(q) + "&faces=1&page=99999999&in=" + in)
			if resp.StatusCode != http.StatusOK || strings.Contains(page, "<script>alert(1)") {
				t.Errorf("%.20q in %q: %d", q, in, resp.StatusCode)
			}
		}
	}
	if q := galleryQuery("", libraryDates{}, photoFilters{}, 1, false); len(q) != 0 {
		t.Error("filters that are not set are in the address", q)
	}
}

var _ PictureReader = (*pictures.Reader)(nil)

// The stand-in and the real limits must agree on what is alike, or the tests
// above prove nothing.
func TestTheStandInIsFair(t *testing.T) {
	r := &colorReader{}
	red, err := r.Words("red")
	if err != nil {
		t.Fatal(err)
	}
	sight, err := r.Look(t.Context(), colored(t, color.RGBA{220, 0, 0, 255}, true))
	if err != nil || len(sight.Faces) != 1 {
		t.Fatal(err, sight.Faces)
	}
	if like := red.Score(sight.Meaning, 0); math.Abs(like-1) > 0.05 {
		t.Error(like)
	}
}
