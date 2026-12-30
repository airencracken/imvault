// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/disintegration/imaging"
	"imvault/internal/config"
	"imvault/internal/storage"
)

// largePreviews makes previews large enough to judge sharpness on.
func largePreviews(c *config.Config) { c.PreviewMax = 1600 }

// lookPhoto draws a made-up photo with hard edges.
func lookPhoto(seed uint64) image.Image {
	rng := rand.New(rand.NewPCG(seed, 5))
	img := image.NewNRGBA(image.Rect(0, 0, 1000, 750))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.Gray{uint8(60 + rng.IntN(120))}), image.Point{}, draw.Src)
	for range 40 {
		x, y := rng.IntN(1000), rng.IntN(750)
		c := color.NRGBA{uint8(rng.IntN(256)), uint8(rng.IntN(256)), uint8(rng.IntN(256)), 255}
		draw.Draw(img, image.Rect(x, y, x+40+rng.IntN(250), y+40+rng.IntN(180)), image.NewUniform(c), image.Point{}, draw.Src)
	}
	return img
}

func jpegOf(t *testing.T, img image.Image, quality int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// looksLibrary uploads a photo, two copies of it, a blurry photo and an
// unrelated one, and returns their ids by name.
func looksLibrary(t *testing.T, h *harness, member *session) map[string]string {
	t.Helper()
	boat := lookPhoto(1)
	resp, body := member.upload(map[string]string{"visibility": "private"}, []uploadFile{
		{name: "boat.jpg", data: jpegOf(t, boat, 92)},
		{name: "boat-small.jpg", data: jpegOf(t, imaging.Resize(boat, 700, 0, imaging.Lanczos), 70)},
		{name: "boat-again.jpg", data: jpegOf(t, boat, 40)},
		{name: "shaky.jpg", data: jpegOf(t, imaging.Blur(lookPhoto(2), 6), 90)},
		{name: "garden.jpg", data: jpegOf(t, lookPhoto(3), 90)},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatal("upload", resp.StatusCode, body)
	}
	ids := map[string]string{}
	rows, err := h.store.DB().QueryContext(t.Context(), "SELECT original_name,id FROM files")
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, rows)
	for rows.Next() {
		var name, id string
		if err := rows.Scan(&name, &id); err != nil {
			t.Fatal(err)
		}
		ids[strings.TrimSuffix(name, ".jpg")] = id
	}
	if err := rows.Err(); err != nil || len(ids) != 5 {
		t.Fatal("uploaded", ids, err)
	}
	return ids
}

func TestUploadsAreComparedAndAnswersAreRemembered(t *testing.T) {
	h := newLibraryHarness(t, largePreviews)
	member := h.sessionFor(t, h.seedUser("olive").ID)
	stranger := h.sessionFor(t, h.seedUser("ash").ID)
	ids := looksLibrary(t, h, member)

	for _, path := range []string{"/duplicates", "/duplicates/lookalikes"} {
		resp, page := member.get(path)
		if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") ||
			!strings.Contains(page, `aria-label="3 photos that look alike"`) || strings.Contains(page, `id="file-`+ids["garden"]) ||
			!strings.Contains(page, `>Largest file</span>`) || !strings.Contains(page, "1000×750") || strings.Contains(page, "still looking") {
			t.Fatalf("%s: %d\n%s", path, resp.StatusCode, page)
		}
	}
	for _, path := range []string{"/duplicates", "/duplicates/blurry"} {
		_, page := member.get(path)
		_, list, _ := strings.Cut(page, ">Blurry photos</h")
		if !strings.Contains(list, `id="file-`+ids["shaky"]) || strings.Contains(list, `id="file-`+ids["garden"]) || strings.Contains(list, `id="file-`+ids["boat"]) {
			t.Fatalf("%s lists the wrong blurry photos\n%s", path, list)
		}
	}
	for _, path := range []string{"/duplicates", "/duplicates/lookalikes", "/duplicates/blurry"} {
		if _, page := stranger.get(path); strings.Contains(page, `id="file-`) || strings.Contains(page, "boat") {
			t.Errorf("%s shows another member's photos", path)
		}
		if resp, _ := h.get(path); resp.StatusCode != http.StatusSeeOther {
			t.Errorf("%s: a guest got %d", path, resp.StatusCode)
		}
	}

	// A photo opened from a list leads back to its place there.
	_, page := member.get("/duplicates/blurry")
	_, rest, _ := strings.Cut(page, `<a class="thumb" href="`)
	link, _, _ := strings.Cut(rest, `"`)
	if _, photo := member.get(strings.ReplaceAll(link, "&amp;", "&")); !strings.Contains(photo, "Back to blurry photos") || !strings.Contains(photo, "/duplicates/blurry#file-"+ids["shaky"]) {
		t.Error("the photo does not lead back to the list", link)
	}

	different := url.Values{"file": {ids["boat-small"]}, "with": {ids["boat"], ids["boat-again"]}, "next": {"/duplicates/lookalikes"}}
	for name, form := range map[string]url.Values{
		"from nobody's photo": {"file": {ids["boat-small"]}, "with": {"nope"}},
		"another member's":    different,
	} {
		actor := member
		if name == "another member's" {
			actor = stranger
		}
		if resp, _ := actor.post("/duplicates/different", form); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
	if resp, _ := member.post("/duplicates/different", url.Values{"file": {ids["boat"]}}); resp.StatusCode != http.StatusBadRequest {
		t.Error("an answer without others", resp.StatusCode)
	}
	if resp, _ := member.post("/duplicates/delete-everything", url.Values{}); resp.StatusCode != http.StatusNotFound {
		t.Error("an unknown answer", resp.StatusCode)
	}
	if resp, _ := h.newSession(t).post("/duplicates/fine", url.Values{"file": {ids["shaky"]}}); resp.StatusCode != http.StatusSeeOther {
		t.Error("a guest's answer", resp.StatusCode)
	}
	resp, _ := member.post("/duplicates/different", different)
	if to, err := resp.Location(); err != nil || resp.StatusCode != http.StatusSeeOther || to.Path != "/duplicates/lookalikes" {
		t.Fatal("answering", resp.StatusCode, err)
	}
	if _, page := member.get("/duplicates/lookalikes"); !strings.Contains(page, `aria-label="2 photos that look alike"`) || strings.Contains(page, ids["boat-small"]) || !strings.Contains(page, "Show them again") {
		t.Fatal("the answer was forgotten")
	}
	away := url.Values{"file": {ids["shaky"]}, "next": {"https://example.com/"}}
	if resp, _ := member.post("/duplicates/fine", away); resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/duplicates") {
		t.Fatal("answering fine", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, page := member.get("/duplicates/blurry"); strings.Contains(page, ids["shaky"]) || !strings.Contains(page, "Show them again") {
		t.Fatal("a fine photo is still listed")
	}
	for _, answer := range []string{"forget-different", "forget-fine"} {
		if resp, _ := member.post("/duplicates/"+answer, url.Values{}); resp.StatusCode != http.StatusSeeOther {
			t.Fatal(answer, resp.StatusCode)
		}
	}
	if _, page := member.get("/duplicates"); !strings.Contains(page, `aria-label="3 photos that look alike"`) || !strings.Contains(page, `id="file-`+ids["shaky"]) {
		t.Fatal("the answers were not taken back")
	}

	// Clearing out goes through Trash and nothing else changes.
	if resp, _ := member.post("/f/"+ids["boat-again"]+"/delete", url.Values{"next": {"/duplicates/lookalikes"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatal("Trash", resp.StatusCode)
	}
	if _, page := member.get("/duplicates/lookalikes"); !strings.Contains(page, `aria-label="2 photos that look alike"`) {
		t.Fatal("the set did not shrink")
	}
	for name, id := range ids {
		if file, err := h.store.FileForModeration(t.Context(), id); err != nil || (file.TrashedAt != nil) != (name == "boat-again") {
			t.Errorf("%s: %+v %v", name, file, err)
		}
	}
}

// awayStorage fails to open what it is told to.
type awayStorage struct {
	storage.Backend
	away  func(key string) bool
	opens int
}

func (a *awayStorage) Open(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	a.opens++
	if a.away(key) {
		return nil, errors.New("storage is unreachable")
	}
	return a.Backend.Open(ctx, key)
}

func TestStoredPhotosAreMeasuredInTheBackground(t *testing.T) {
	h := newLibraryHarness(t, largePreviews)
	member := h.sessionFor(t, h.seedUser("olive").ID)
	ids := looksLibrary(t, h, member)
	forget := func() {
		t.Helper()
		if _, err := h.store.DB().ExecContext(t.Context(), "DELETE FROM photo_looks"); err != nil {
			t.Fatal(err)
		}
	}
	onward := func(time.Duration) bool { return true }
	forget()
	if _, page := member.get("/duplicates"); !strings.Contains(page, "still looking through your photos") || strings.Contains(page, `id="file-`) {
		t.Fatal("unmeasured photos were listed, or not mentioned")
	}

	// It opens previews and never originals.
	backend := h.srv.objects
	watched := &awayStorage{Backend: backend, away: func(key string) bool { return !strings.HasPrefix(key, "preview/") }}
	h.srv.objects = watched
	if n, err := h.srv.measureStored(t.Context(), onward); err != nil || n != 5 || watched.opens != 5 {
		t.Fatal("measured", n, watched.opens, err)
	}
	if n, err := h.srv.measureStored(t.Context(), onward); err != nil || n != 0 || watched.opens != 5 {
		t.Fatal("measured again", n, watched.opens, err)
	}
	if _, page := member.get("/duplicates"); !strings.Contains(page, `aria-label="3 photos that look alike"`) || !strings.Contains(page, `id="file-`+ids["shaky"]) || strings.Contains(page, "still looking") {
		t.Fatal("measured photos are not listed")
	}

	// Stopping keeps what is done, and the next round finishes the rest.
	forget()
	done := 0
	if n, err := h.srv.measureStored(t.Context(), func(time.Duration) bool { done++; return done < 2 }); err != nil || n != 2 {
		t.Fatal("stopped after", n, err)
	}
	if n, err := h.srv.measureStored(t.Context(), onward); err != nil || n != 3 {
		t.Fatal("went on with", n, err)
	}

	// One missing preview does not hold up the others and is tried again.
	forget()
	file, err := h.store.FileByID(t.Context(), ids["garden"])
	if err != nil {
		t.Fatal(err)
	}
	h.srv.objects = &awayStorage{Backend: backend, away: func(key string) bool { return key == file.PreviewKey }}
	if n, err := h.srv.measureStored(t.Context(), onward); err == nil || n != 4 {
		t.Fatal("with one missing", n, err)
	}
	h.srv.objects = backend
	if n, err := h.srv.measureStored(t.Context(), onward); err != nil || n != 1 {
		t.Fatal("afterward", n, err)
	}

	// With the storage away it gives up for now instead of asking for each.
	forget()
	if _, err := h.store.DB().ExecContext(t.Context(), `INSERT INTO blobs (sha256, size, object_key, preview_key, refcount, created_at)
		VALUES ('x1', 1, 'o1', 'p1', 1, 1), ('x2', 1, 'o2', 'p2', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	gone := &awayStorage{Backend: backend, away: func(string) bool { return true }}
	h.srv.objects = gone
	if n, err := h.srv.measureStored(t.Context(), onward); err == nil || n != 0 || gone.opens != maxMeasureFailures {
		t.Fatal("with the storage away", n, gone.opens, err)
	}

	if _, err := h.store.DB().ExecContext(t.Context(), "DELETE FROM blobs WHERE sha256 IN ('x1', 'x2')"); err != nil {
		t.Fatal(err)
	}

	// A preview that is not a picture is looked at once.
	h.srv.objects = backend
	if _, err := backend.Save(t.Context(), file.PreviewKey, strings.NewReader("not a picture")); err != nil {
		t.Fatal(err)
	}
	if n, err := h.srv.measureStored(t.Context(), onward); err != nil || n != 5 {
		t.Fatal("with a broken preview", n, err)
	}
	if n, err := h.srv.measureStored(t.Context(), onward); err != nil || n != 0 {
		t.Fatal("the broken preview was read again", n, err)
	}
}

func TestMeasuringStopsWithTheServer(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan bool)
	go func() { h.srv.measureLoop(ctx); close(stopped) }()
	cancel()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("still running")
	}
}

func TestLookalikesArePaged(t *testing.T) {
	r, err := http.NewRequest(http.MethodGet, "/duplicates/lookalikes?page=99", nil)
	if err != nil {
		t.Fatal(err)
	}
	if page, view := paginate(r, lookalikesPerPage+1, lookalikesPerPage); page != 2 || view.TotalPages != 2 {
		t.Fatal(page, view)
	}
}
