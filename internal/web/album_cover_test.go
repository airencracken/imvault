// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"imvault/internal/store"
)

// collageOrder lists the file ids in the first collage on a page, in order.
func collageOrder(body, slug string) []string {
	card := regexp.MustCompile(`(?s)<li class="album-card comfy-collage-host">.*?</li>`).FindAllString(body, -1)
	for _, c := range card {
		if !strings.Contains(c, `/a/`+slug+`"`) {
			continue
		}
		var ids []string
		for _, m := range regexp.MustCompile(`/f/([a-z0-9-]+)/thumb`).FindAllStringSubmatch(c, -1) {
			ids = append(ids, m[1])
		}
		return ids
	}
	return nil
}

func TestPinnedCoverLeadsEveryViewersCollage(t *testing.T) {
	f := newShareFixture(t)
	reader := f.h.sessionFor(t, f.h.seedUser("cover-reader").ID)

	_, body := f.ownerS.get("/a/" + f.album.Slug)
	if strings.Count(body, "Use as cover") < 3 || strings.Contains(body, `<span class="badge">Cover</span>`) {
		t.Fatal("the owner is not offered covers, or one is pinned already")
	}
	// Pin the oldest photo the reader can see.
	response, _ := f.ownerS.post("/a/"+f.album.Slug+"/cover", url.Values{"file": {f.ids["owner-members"]}})
	if response.StatusCode != http.StatusSeeOther {
		t.Fatal("pin", response.StatusCode)
	}
	if _, body := f.ownerS.get("/a/" + f.album.Slug); !strings.Contains(body, `<span class="badge">Cover</span>`) || !strings.Contains(body, "Unpin") {
		t.Fatal("the pinned cover is not marked on the album page")
	}
	_, body = reader.get("/albums")
	if order := collageOrder(body, f.album.Slug); len(order) == 0 || order[0] != f.ids["owner-members"] {
		t.Fatal("the pinned cover does not lead the reader's collage", order)
	}

	// A cover the viewer may not open is left off their collage, not shown.
	if response, _ := f.ownerS.post("/a/"+f.album.Slug+"/cover", url.Values{"file": {f.ids["owner-private"]}}); response.StatusCode != http.StatusSeeOther {
		t.Fatal("pin private", response.StatusCode)
	}
	_, body = reader.get("/albums")
	if strings.Contains(body, f.ids["owner-private"]) {
		t.Fatal("a private cover reached a reader who cannot open it")
	}
	_, body = f.ownerS.get("/albums")
	if order := collageOrder(body, f.album.Slug); len(order) == 0 || order[0] != f.ids["owner-private"] {
		t.Fatal("the owner's collage does not lead with the private cover", order)
	}

	// Share links follow the pin when they may show the file.
	code := f.makeLink(t, f.ownerS, url.Values{})
	_, summary := f.h.newSession(t).get("/s/" + code + "/summary")
	if i, j := strings.Index(summary, f.ids["owner-private"]), strings.Index(summary, f.ids["guest-public"]); i < 0 || j < 0 || i > j {
		t.Fatal("the share link cover does not lead with the pin", summary)
	}
	if response, _ := f.ownerS.post("/a/"+f.album.Slug+"/cover", url.Values{"file": {f.ids["guest-members"]}}); response.StatusCode != http.StatusSeeOther {
		t.Fatal("pin contributor's", response.StatusCode)
	}
	if _, summary := f.h.newSession(t).get("/s/" + code + "/summary"); strings.Contains(summary, f.ids["guest-members"]) {
		t.Fatal("pinning a contributor's members-only photo leaked it through a share link")
	}

	// Unpinning goes back to newest first.
	if response, _ := f.ownerS.post("/a/"+f.album.Slug+"/cover", url.Values{"file": {""}}); response.StatusCode != http.StatusSeeOther {
		t.Fatal("unpin", response.StatusCode)
	}
	if cover, err := f.h.store.AlbumCoverID(t.Context(), f.album.ID); err != nil || cover != "" {
		t.Fatal("unpin left a cover", cover, err)
	}
}

func TestPinnedCoverClearsWhenTheFileLeaves(t *testing.T) {
	f := newShareFixture(t)
	pin := func(id string) {
		t.Helper()
		if err := f.h.store.SetAlbumCover(t.Context(), f.album.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	cover := func() string {
		t.Helper()
		id, err := f.h.store.AlbumCoverID(t.Context(), f.album.ID)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	pin(f.ids["owner-members"])
	if err := f.h.store.RemoveFileFromAlbum(t.Context(), f.album.ID, f.ids["owner-members"]); err != nil {
		t.Fatal(err)
	}
	if cover() != "" {
		t.Fatal("removing the file from the album kept it as the cover")
	}
	pin(f.ids["guest-public"])
	if _, err := f.h.store.DB().ExecContext(t.Context(), `DELETE FROM files WHERE id = ?`, f.ids["guest-public"]); err != nil {
		t.Fatal(err)
	}
	if cover() != "" {
		t.Fatal("deleting the file kept it as the cover")
	}
	pin(f.ids["owner-private"])
	if err := f.h.store.SetAlbumCover(t.Context(), f.album.ID, "outside-album"); err != store.ErrNotFound {
		t.Fatal("a file outside the album became the cover", err)
	}
	if err := f.h.store.SetAlbumCover(t.Context(), f.album.ID, "owner-trashed"); err != store.ErrNotFound {
		t.Fatal("a trashed file became the cover", err)
	}
	if cover() != f.ids["owner-private"] {
		t.Fatal("a refused pin changed the cover")
	}
}

func TestOnlyAlbumAdministratorsChooseTheCover(t *testing.T) {
	f := newShareFixture(t)
	contributor := f.h.sessionFor(t, f.contributor.ID)
	if _, body := contributor.get("/a/" + f.album.Slug); strings.Contains(body, "Use as cover") {
		t.Fatal("a contributor is offered the cover control")
	}
	if response, _ := contributor.post("/a/"+f.album.Slug+"/cover", url.Values{"file": {f.ids["guest-public"]}}); response.StatusCode != http.StatusForbidden {
		t.Fatal("a contributor chose the cover", response.StatusCode)
	}
	for _, bad := range []string{"outside-album", "owner-trashed", "no-such-file", "' OR 1=1 --", strings.Repeat("x", 5000)} {
		if response, _ := f.ownerS.post("/a/"+f.album.Slug+"/cover", url.Values{"file": {bad}}); response.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%.20q: %d", bad, response.StatusCode)
		}
	}
	request, err := http.NewRequest(http.MethodPost, f.h.server.URL+"/a/"+f.album.Slug+"/cover", strings.NewReader("file="+f.ids["owner-members"]))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := f.ownerS.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, response.Body)
	if response.StatusCode != http.StatusForbidden {
		t.Fatal("the cover changed without a CSRF token", response.StatusCode)
	}
	if cover, _ := f.h.store.AlbumCoverID(t.Context(), f.album.ID); cover != "" {
		t.Fatal("refused requests pinned a cover", cover)
	}
}
