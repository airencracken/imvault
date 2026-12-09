// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"imvault/internal/models"
)

func stackThumbnail(t *testing.T, offset uint8, vertical bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 48, 48))
	for y := range 48 {
		for x := range 48 {
			n := uint8(x*4) + offset
			if vertical {
				n = uint8(y * 4)
			}
			img.SetRGBA(x, y, color.RGBA{223 - n, n, 82, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestPhotoStacksSuggestAndKeepOwnedPhotos(t *testing.T) {
	h, owner, _ := setupAlbumPage(t)
	other := h.seedUser("stack-viewer")
	member, outsider := h.sessionFor(t, owner.ID), h.sessionFor(t, other.ID)
	seed := func(id string, actor int64, raw []byte) {
		t.Helper()
		sum := fmt.Sprintf("%x", sha256.Sum256(raw))
		key := "thumb/" + id + ".png"
		if _, err := h.srv.objects.Save(t.Context(), key, bytes.NewReader(raw)); err != nil {
			t.Fatal(err)
		}
		if err := h.store.EnsureBlob(t.Context(), sum, int64(len(raw)), key, key, key, ""); err != nil {
			t.Fatal(err)
		}
		if err := h.store.CreateFile(t.Context(), &models.File{
			ID: id, UserID: &actor, OriginalName: id + ".png", Ext: "png", Mime: "image/png",
			Width: 48, Height: 48, Kind: models.KindImage, Size: int64(len(raw)), SHA256: sum, CreatedAt: time.Now(),
			Visibility: models.VisibilityPublic,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("original-shot", owner.ID, stackThumbnail(t, 0, false))
	seed("edited-shot", owner.ID, stackThumbnail(t, 4, false))
	seed("unrelated-shot", owner.ID, stackThumbnail(t, 0, true))
	seed("other-owners-shot", other.ID, stackThumbnail(t, 8, false))
	for route, want := range map[string]int{
		"/photo-stacks/0":                                  http.StatusNotFound,
		"/photo-stacks/bogus":                              http.StatusNotFound,
		"/photo-stacks/9223372036854775808":                http.StatusNotFound,
		"/photo-stacks?review=1&batch=0":                   http.StatusBadRequest,
		"/photo-stacks?review=1&batch=9223372036854775807": http.StatusBadRequest,
		"/photo-stacks?batch=0":                            http.StatusOK,
	} {
		if result, _ := member.get(route); result.StatusCode != want {
			t.Errorf("%s: got HTTP %d, want %d", route, result.StatusCode, want)
		}
	}
	resp, body := member.get("/photo-stacks?review=1")
	if resp.StatusCode != 200 || !strings.Contains(body, "original-shot.png") || !strings.Contains(body, "edited-shot.png") ||
		strings.Contains(body, "unrelated-shot.png") || strings.Contains(body, "other-owners-shot.png") {
		t.Fatalf("review included the wrong photos: %d %s", resp.StatusCode, body)
	}
	create := func(files ...string) (*http.Response, string) {
		return member.post("/photo-stacks", url.Values{"action": {"create"}, "file": files, "cover": {"original-shot"}})
	}
	if res, _ := create("original-shot", "other-owners-shot"); res.StatusCode != 404 {
		t.Fatalf("forged membership was accepted: %d", res.StatusCode)
	}
	if stacks, err := h.store.PhotoStacks(t.Context(), owner.ID); err != nil || len(stacks) != 0 {
		t.Fatalf("failed action left a partial stack: %v %v", stacks, err)
	}
	resp, _ = create("original-shot", "edited-shot")
	path := resp.Header.Get("Location")
	if resp.StatusCode != 303 || !strings.HasPrefix(path, "/photo-stacks/") {
		t.Fatalf("save stack did not redirect to the stack: %d %q", resp.StatusCode, path)
	}
	if res, _ := outsider.get(path); res.StatusCode != 404 {
		t.Fatal("owner's photo stack exposed to others")
	}
	if res, _ := outsider.post(path, url.Values{"action": {"remove"}}); res.StatusCode != 404 {
		t.Fatal("another user removed an owned stack")
	}
	if res, _ := member.post(path, url.Values{"action": {"cover"}, "cover": {"unrelated-shot"}}); res.StatusCode != 404 {
		t.Fatal("unrelated photo became the cover")
	}
	if res, _ := member.post(path, url.Values{"action": {"cover"}, "cover": {"edited-shot"}}); res.StatusCode != 303 {
		t.Fatal("owner could not change cover")
	}
	if res, body := member.get("/photo-stacks"); res.StatusCode != 200 || !strings.Contains(body, ">edited-shot.png</a>") {
		t.Fatal("changed cover did not appear in stack list")
	}
	if res, _ := member.post(path, url.Values{"action": {"remove"}}); res.StatusCode != 303 {
		t.Fatal("could not unstack the photos")
	}
	for _, id := range []string{"original-shot", "edited-shot"} {
		if _, err := h.store.FileByID(t.Context(), id); err != nil {
			t.Fatal("unstacking removed a file", err)
		}
	}
}
