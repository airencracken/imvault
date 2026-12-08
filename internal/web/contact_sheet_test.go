// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"imvault/internal/models"
)

func TestAlbumContactSheetPreservesPermissionsAndPagination(t *testing.T) {
	h, owner, album := setupAlbumPage(t)
	now := time.Now()
	for i := range defaultPageSize + 1 {
		seedAlbumPageFile(t, h, owner.ID, fmt.Sprintf("contact-public-%03d", i), now.Add(time.Duration(i)*time.Second), models.VisibilityPublic, nil, album)
	}
	seedAlbumPageFile(t, h, owner.ID, "private-print", now.Add(time.Hour), models.VisibilityPrivate, nil, album)
	path := "/a/" + album.Slug
	if r, body := h.get(path + "?page=2"); r.StatusCode != http.StatusOK || !strings.Contains(body, `href="?view=contact-sheet&amp;page=2"`) {
		t.Fatal("album page lost its contact sheet link")
	}
	if r, body := h.get(path + "?view=contact-sheet&page=2"); r.StatusCode != http.StatusOK ||
		strings.Count(body, "<figure>") != 1 || !strings.Contains(body, "Sheet 2 of 2") ||
		!strings.Contains(body, `href="`+path+`?page=2">Back to album`) || !strings.Contains(body, `?view=contact-sheet&amp;page=1`) {
		t.Fatal("contact sheet did not paginate visible thumbnails", r.StatusCode)
	}
	if r, body := h.get(path + "?view=contact-sheet"); r.StatusCode != http.StatusOK || strings.Contains(body, "private-print") {
		t.Fatal("public contact sheet revealed a private photo")
	}
	member := h.sessionFor(t, owner.ID)
	if r, body := member.get(path + "?view=contact-sheet"); r.StatusCode != http.StatusOK || !strings.Contains(body, "private-print") {
		t.Fatal("owner's sheet did not contain their private photo")
	}
	if r, _ := h.get("/a/this-does-not-exist?view=contact-sheet"); r.StatusCode != http.StatusNotFound {
		t.Fatal("unknown albums should return 404", r.StatusCode)
	}
}
