// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"math/rand"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"testing/quick"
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
	// Five public and one members-only photo are visible; four are on the
	// cover, so the chip counts two and never the private, expired or trashed.
	if !strings.Contains(body, `<span class="album-collage-more">+2</span>`) {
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

func TestAlbumCoversPairTilesWithCounts(t *testing.T) {
	tiles := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("/f/t%d/thumb", i)
		}
		return out
	}
	cases := []struct {
		name    string
		count   int
		preview []string
		want    albumCover
	}{
		{"empty album", 0, nil, albumCover{Empty: true}},
		{"one photo", 1, tiles(1), albumCover{Tiles: tiles(1)}},
		{"exactly four", 4, tiles(4), albumCover{Tiles: tiles(4)}},
		{"more than the cover holds", 12, tiles(4), albumCover{Tiles: tiles(4), More: 8}},
		{"clips without thumbnails are not empty", 3, nil, albumCover{More: 3}},
		{"photos and a clip", 3, tiles(2), albumCover{Tiles: tiles(2), More: 1}},
		{"store returned too many", 6, tiles(6), albumCover{Tiles: tiles(4), More: 2}},
		{"count lags the previews", 1, tiles(3), albumCover{Tiles: tiles(3)}},
		{"negative count", -1, nil, albumCover{Empty: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			album := &models.Album{ID: 7, FileCount: c.count}
			got := albumCovers(map[int64][]string{7: c.preview}, []*models.Album{album})[7]
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestAlbumCoversCoverEveryListedAlbum(t *testing.T) {
	own := []*models.Album{{ID: 1, FileCount: 2}, {ID: 2}}
	shared := []*models.Album{{ID: 3, FileCount: 5}}
	// Unreadable previews leave a nil map: albums with files must not claim
	// to be empty, and the empty one still says so.
	covers := albumCovers(nil, own, shared)
	if len(covers) != 3 || covers[1].Empty || covers[3].Empty || !covers[2].Empty || covers[3].More != 5 {
		t.Fatalf("covers without previews: %+v", covers)
	}
	if got := albumCovers(nil); len(got) != 0 {
		t.Fatalf("no albums should give no covers: %+v", got)
	}
}

func TestAlbumCoverInvariants(t *testing.T) {
	property := func(count int16, previewCount uint8) bool {
		previews := make([]string, int(previewCount)%10)
		for i := range previews {
			previews[i] = fmt.Sprintf("/f/%d/thumb", i)
		}
		album := &models.Album{ID: 9, FileCount: int(count)}
		cover := albumCovers(map[int64][]string{9: previews}, []*models.Album{album})[9]
		switch {
		case len(cover.Tiles) > maxCoverTiles, cover.More < 0:
			return false
		case cover.Empty && (len(cover.Tiles) > 0 || cover.More > 0):
			return false
		case len(cover.Tiles) != min(len(previews), maxCoverTiles):
			return false
		case album.FileCount > 0 && len(cover.Tiles)+cover.More != album.FileCount && album.FileCount >= len(cover.Tiles):
			return false
		}
		for i, tile := range cover.Tiles {
			if tile != previews[i] {
				return false // newest first is kept
			}
		}
		return true
	}
	config := &quick.Config{MaxCount: 2000, Rand: rand.New(rand.NewSource(1))}
	if err := quick.Check(property, config); err != nil {
		t.Fatal(err)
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
	cards := regexp.MustCompile(`(?s)<li class="album-card">.*?</li>`).FindAllString(body, -1)
	if len(cards) != 3 {
		t.Fatalf("want three album cards, got %d", len(cards))
	}
	byTitle := map[string]string{}
	for _, card := range cards {
		if !strings.Contains(card, `class="album-collage`) || !strings.Contains(card, `aria-hidden="true"`) {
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
	if !strings.Contains(byTitle["photos"], `data-tiles="1"`) || !strings.Contains(byTitle["photos"], `<span class="album-tile"><img src="/f/cover-tile/thumb?v=`) ||
		strings.Contains(byTitle["photos"], "album-collage-more") {
		t.Fatal("single photo cover is wrong", byTitle["photos"])
	}
	if !strings.Contains(byTitle["empty"], "album-collage-blank") || !strings.Contains(byTitle["empty"], "No photos yet") {
		t.Fatal("empty album did not get its placeholder", byTitle["empty"])
	}
	if !strings.Contains(byTitle["clips"], "album-collage-blank") || strings.Contains(byTitle["clips"], "No photos yet") ||
		strings.Contains(byTitle["clips"], "<img") {
		t.Fatal("an album of posterless clips must not claim to be empty", byTitle["clips"])
	}
}
