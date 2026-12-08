// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"crypto/sha256"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/comfylib/navigation"
	"imvault/internal/models"
)

func TestDuplicateReviewKeepsLibraryBoundaries(t *testing.T) {
	h, owner, _ := setupAlbumPage(t)
	other := h.seedUser("other-photographer")
	member := h.sessionFor(t, owner.ID)
	now := time.Now()
	expired := now.Add(-time.Hour)
	seedAlbumPageFile(t, h, owner.ID, "a-print", now, models.VisibilityPrivate, nil, nil)
	seedAlbumPageFile(t, h, owner.ID, "b-print", now, models.VisibilityPublic, nil, nil)
	seedAlbumPageFile(t, h, owner.ID, "expired-print", now, models.VisibilityPublic, &expired, nil)
	seedAlbumPageFile(t, h, other.ID, "other-private", now, models.VisibilityPrivate, nil, nil)
	seedAlbumPageFile(t, h, other.ID, "other-public", now, models.VisibilityPublic, nil, nil)
	for _, id := range []string{"trash-print", "trash-other"} {
		seedAlbumPageFile(t, h, owner.ID, id, now, models.VisibilityPrivate, nil, nil)
		if resp, _ := member.post("/f/"+id+"/delete", url.Values{}); resp.StatusCode != http.StatusSeeOther {
			t.Fatal("could not trash a copy", resp.StatusCode)
		}
	}
	resp, page := member.get("/duplicates")
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") ||
		strings.Count(page, ">Review 2 copies</a>") != 1 || !strings.Contains(page, `href="/duplicates/a-print"`) {
		t.Fatal("overview did not show exactly one private group of two copies", resp.StatusCode)
	}
	if resp, body := h.get("/duplicates"); resp.StatusCode != http.StatusSeeOther ||
		!strings.HasPrefix(resp.Header.Get("Location"), "/login?") || strings.Contains(body, "a-print") {
		t.Fatal("guest did not get the expected sign-in redirect", resp.StatusCode, resp.Header.Get("Location"))
	}
	admin := h.provisionAdmin("review-admin")
	for _, viewer := range []*session{h.sessionFor(t, other.ID), h.sessionFor(t, admin.ID)} {
		if resp, _ := viewer.get("/duplicates/a-print"); resp.StatusCode != http.StatusNotFound {
			t.Fatal("another account could use the owner's representative", resp.StatusCode)
		}
	}
	for _, id := range []string{"other-public", "trash-print", "expired-print", "%27%20OR%201=1"} {
		if resp, _ := member.get("/duplicates/" + id); resp.StatusCode != http.StatusNotFound {
			t.Fatal("unusable representative resolved", id, resp.StatusCode)
		}
	}
	back := "/duplicates/a-print#file-b-print"
	detail := navigation.Link("/f/b-print", back)
	resp, page = member.get("/duplicates/a-print")
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, `href="`+html.EscapeString(detail)+`"`) ||
		strings.Contains(page, "other-public") || strings.Contains(page, "trash-print") || strings.Contains(page, "expired-print") {
		t.Fatal("group exposed the wrong copies or lost the detail link", resp.StatusCode)
	}
	if resp, body := member.get(detail); resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, `href="`+back+`">Back to duplicate uploads`) || !strings.Contains(body, `name="next" value="/duplicates"`) {
		t.Fatal("photo detail lost its review position", resp.StatusCode)
	}
	resp, _ = member.post("/f/b-print/delete", url.Values{"next": {"/duplicates"}})
	target, err := resp.Location()
	if resp.StatusCode != http.StatusSeeOther || err != nil || target.Path != "/duplicates" {
		t.Fatal("could not trash the extra copy", resp.StatusCode)
	}
	if _, body := member.get("/duplicates"); !strings.Contains(body, "No duplicate uploads in your library.") {
		t.Fatal("the remaining single file was still listed as a duplicate")
	}
}

func TestDuplicateReviewPaginationUsesGroupsAndKeepsCopyPositions(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("photo-editor")
	member := h.sessionFor(t, owner.ID)
	now := time.Now()
	for group := range defaultPageSize + 1 {
		sha := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprint(group))))
		if err := h.store.EnsureBlob(t.Context(), sha, 64, "original-"+sha, "thumb-"+sha, "", ""); err != nil {
			t.Fatal(err)
		}
		copies := 2
		if group == 0 {
			copies = defaultPageSize + 1
		}
		for index := range copies {
			id := fmt.Sprintf("g%03d-c%03d", group, index)
			file := &models.File{ID: id, UserID: &owner.ID, OriginalName: id + ".png", SHA256: sha,
				Ext: "png", Mime: "image/png", Size: 64, Kind: models.KindImage, Visibility: models.VisibilityPrivate,
				CreatedAt: now.Add(time.Duration(group) * time.Second)}
			if err := h.store.CreateFile(t.Context(), file); err != nil {
				t.Fatal(err)
			}
		}
	}
	if resp, body := member.get("/duplicates?page=2"); resp.StatusCode != http.StatusOK ||
		strings.Count(body, `class="card"`) != 1 || !strings.Contains(body, `/duplicates/g000-c000`) {
		t.Fatal("pagination split or skipped a group", resp.StatusCode)
	}
	path := "/duplicates/g000-c000?page=2"
	back := navigation.Link("/f/g000-c000", path+"#file-g000-c000")
	if resp, body := member.get(path); resp.StatusCode != http.StatusOK || strings.Count(body, `class="card"`) != 1 ||
		!strings.Contains(body, `href="`+html.EscapeString(back)+`"`) {
		t.Fatal("copy page did not retain the page and row in its link", resp.StatusCode)
	}
}
