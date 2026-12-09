// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"net/http"
	"regexp"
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
	if response.StatusCode != http.StatusOK || !strings.Contains(body, `class="comfy-collage" data-tiles="4"`) ||
		!strings.Contains(body, "/f/members-tile/thumb?v=") || !strings.Contains(body, "/f/public-tile-4/thumb?v=") {
		t.Fatal("member did not get the expected collage", response.StatusCode, body)
	}
	for _, missing := range []string{"private-tile", "expired-tile", "trashed-tile", "secret-album-tile", "public-tile-0", "public-tile-1"} {
		if strings.Contains(body, missing) {
			t.Fatal("inaccessible or out-of-range tile appeared", missing)
		}
	}
	// Five public and one members-only photo are visible; four are on the
	// cover, so the chip counts two and never the private, expired or trashed.
	if !strings.Contains(body, `<span class="comfy-collage-more">+2</span>`) {
		t.Fatal("member's cover did not count the visible files beyond it", body)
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

func TestAlbumCoversCoverEveryListedAlbum(t *testing.T) {
	own := []*models.Album{{ID: 1, FileCount: 2}, {ID: 2}}
	shared := []*models.Album{{ID: 3, FileCount: 5}}
	// Unreadable previews leave a nil map: albums with files must not claim
	// to be empty, and the empty one still says so.
	covers := albumCovers(nil, own, shared)
	if len(covers) != 3 || covers[1].Empty != "" || covers[3].Empty != "" || covers[2].Empty != "No photos yet" || covers[3].More != 5 {
		t.Fatalf("covers without previews: %+v", covers)
	}
	if got := albumCovers(nil); len(got) != 0 {
		t.Fatalf("no albums should give no covers: %+v", got)
	}
}

func TestAlbumCardsAlwaysHaveACover(t *testing.T) {
	h, owner, album := setupAlbumPage(t)
	now := time.Now()
	seedAlbumPageFile(t, h, owner.ID, "cover-tile", now, models.VisibilityPublic, nil, album)

	_, err := h.store.CreateAlbum(t.Context(), owner.ID, store.AlbumInput{Title: "Nothing <b>yet</b>", Visibility: models.VisibilityPublic})
	if err != nil {
		t.Fatal(err)
	}
	clips, err := h.store.CreateAlbum(t.Context(), owner.ID, store.AlbumInput{Title: "Only clips", Visibility: models.VisibilityPublic})
	if err != nil {
		t.Fatal(err)
	}
	const posterless = "album-cover-posterless-blob"
	if err := h.store.EnsureBlob(t.Context(), posterless, 64, "original", "", "", ""); err != nil {
		t.Fatal(err)
	}
	clip := &models.File{ID: "posterless-clip", UserID: &owner.ID, OriginalName: "clip.webm", Ext: "webm",
		Mime: "video/webm", Kind: models.KindVideo, Size: 64, SHA256: posterless, Visibility: models.VisibilityPublic, CreatedAt: now}
	if err := h.store.CreateFile(t.Context(), clip); err != nil {
		t.Fatal(err)
	}
	if err := h.store.AddFileToAlbum(t.Context(), clips.ID, clip.ID); err != nil {
		t.Fatal(err)
	}

	response, body := h.sessionFor(t, owner.ID).get("/albums")
	if response.StatusCode != http.StatusOK {
		t.Fatal(response.StatusCode, body)
	}
	cards := regexp.MustCompile(`(?s)<li class="album-card comfy-collage-host">.*?</li>`).FindAllString(body, -1)
	if len(cards) != 3 {
		t.Fatalf("want three album cards, got %d", len(cards))
	}
	byTitle := map[string]string{}
	for _, card := range cards {
		if !strings.Contains(card, `class="comfy-collage`) || !strings.Contains(card, `aria-hidden="true"`) {
			t.Fatal("album card without a decorative cover", card)
		}
		switch {
		case strings.Contains(card, "Big Trip"):
			byTitle["photos"] = card
		case strings.Contains(card, "Only clips"):
			byTitle["clips"] = card
		case strings.Contains(card, "Nothing &lt;b&gt;yet&lt;/b&gt;"):
			byTitle["empty"] = card
		default:
			t.Fatal("unexpected or unescaped card", card)
		}
	}
	if !strings.Contains(byTitle["photos"], `data-tiles="1"`) || !strings.Contains(byTitle["photos"], `<span class="comfy-collage-tile"><img src="/f/cover-tile/thumb?v=`) ||
		strings.Contains(byTitle["photos"], "comfy-collage-more") {
		t.Fatal("single photo cover is wrong", byTitle["photos"])
	}
	if !strings.Contains(byTitle["empty"], "comfy-collage-blank") || !strings.Contains(byTitle["empty"], "No photos yet") {
		t.Fatal("empty album did not get its placeholder", byTitle["empty"])
	}
	if !strings.Contains(byTitle["clips"], "comfy-collage-blank") || strings.Contains(byTitle["clips"], "No photos yet") ||
		strings.Contains(byTitle["clips"], "<img") {
		t.Fatal("an album of posterless clips must not claim to be empty", byTitle["clips"])
	}
}
