// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"imvault/internal/models"
	"imvault/internal/store"
)

func TestAlbumCollagesUseOnlyVisibleThumbnails(t *testing.T) {
	h, owner, album := setupAlbumPage(t)
	viewer := h.seedUser("collage-reader")
	now := time.Now()
	expired := now.Add(-time.Hour)
	for i := range 5 {
		seedAlbumPageFile(t, h, owner.ID, fmt.Sprintf("public-tile-%d", i), now.Add(time.Duration(i)*time.Second), models.VisibilityPublic, nil, album)
	}
	seedAlbumPageFile(t, h, owner.ID, "members-tile", now.Add(time.Minute), models.VisibilityMembers, nil, album)
	seedAlbumPageFile(t, h, owner.ID, "private-tile", now.Add(2*time.Minute), models.VisibilityPrivate, nil, album)
	seedAlbumPageFile(t, h, owner.ID, "expired-tile", now.Add(3*time.Minute), models.VisibilityPublic, &expired, album)
	seedAlbumPageFile(t, h, owner.ID, "trashed-tile", now.Add(4*time.Minute), models.VisibilityPublic, nil, album)
	if err := h.store.TrashFile(t.Context(), "trashed-tile", owner.ID, now); err != nil {
		t.Fatal(err)
	}
	private, err := h.store.CreateAlbum(t.Context(), owner.ID, store.AlbumInput{Title: "Secret album", Visibility: models.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	seedAlbumPageFile(t, h, owner.ID, "secret-album-tile", now, models.VisibilityPublic, nil, private)

	member := h.sessionFor(t, viewer.ID)
	response, body := member.get("/albums")
	if response.StatusCode != http.StatusOK || !strings.Contains(body, `class="album-collage" data-tiles="4"`) ||
		!strings.Contains(body, "/f/members-tile/thumb?v=") || !strings.Contains(body, "/f/public-tile-4/thumb?v=") {
		t.Fatal("member did not get the expected collage", response.StatusCode, body)
	}
	for _, missing := range []string{"private-tile", "expired-tile", "trashed-tile", "secret-album-tile", "public-tile-0", "public-tile-1"} {
		if strings.Contains(body, missing) {
			t.Fatal("inaccessible or out-of-range tile appeared", missing)
		}
	}
	if !strings.Contains(response.Header.Get("Cache-Control"), "no-store") {
		t.Fatal("view-dependent collage can be cached", response.Header)
	}
	if response, _ := member.get("/f/private-tile/thumb"); response.StatusCode != 404 {
		t.Fatal("guessed thumbnail route bypassed visibility", response.StatusCode)
	}
	ownerSession := h.sessionFor(t, owner.ID)
	_, body = ownerSession.get("/albums")
	if !strings.Contains(body, "/f/private-tile/thumb?v=") || !strings.Contains(body, `data-tiles="1"`) ||
		!strings.Contains(body, "/f/secret-album-tile/thumb?v=") {
		t.Fatal("owner did not see the private album and its preview")
	}
	visible, err := h.store.AlbumCollages(t.Context(), viewer.ID, []int64{private.ID})
	if err != nil || len(visible[private.ID]) != 0 {
		t.Fatal("album visibility was skipped in the preview query", visible, err)
	}
}
