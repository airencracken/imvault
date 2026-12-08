package web

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/comfylib/navigation"
	"imvault/internal/models"
	"imvault/internal/store"
)

func TestAlbumPhotoNavigationPaginatesAndRespectsVisibility(t *testing.T) {
	h, owner, album := setupAlbumPage(t)
	now := time.Now().UTC()
	for i := range defaultPageSize + 1 {
		seedAlbumPageFile(t, h, owner.ID, fmt.Sprintf("album-nav-%02d", i), now.Add(time.Duration(2*i)*time.Second), models.VisibilityPublic, nil, album)
	}
	seedAlbumPageFile(t, h, owner.ID, "private-neighbor", now.Add(time.Second), models.VisibilityPrivate, nil, album)
	path := "/a/" + album.Slug
	detail := func(id string, page int) string {
		return navigation.Link("/f/"+id, navigation.Anchor(albumPagePath(path, page), "file-"+id))
	}
	resp, body := h.get(detail("album-nav-01", 1))
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `href="`+html.EscapeString(detail("album-nav-00", 2))+`">Next photo`) ||
		!strings.Contains(body, `href="`+html.EscapeString(detail("album-nav-02", 1))+`">Previous photo`) ||
		strings.Contains(body, "private-neighbor") {
		t.Fatal("guest navigation skipped the next page or revealed a private album file")
	}
	resp, body = h.get(detail("album-nav-00", 2))
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `href="`+html.EscapeString(detail("album-nav-01", 1))+`">Previous photo`) ||
		!strings.Contains(body, `href="`+path+`?page=2#file-album-nav-00">Back to album`) || strings.Contains(body, "Next photo") {
		t.Fatal("last photo did not return to the visible preceding page and the correct album row")
	}
	resp, body = h.get(path + "?page=999")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `href="`+html.EscapeString(detail("album-nav-00", 2))+`"`) {
		t.Fatal("a clamped album page should use its actual page in navigation links")
	}
	hidden, err := h.store.CreateAlbum(t.Context(), owner.ID, store.AlbumInput{
		Title: "Hidden trip", Visibility: models.VisibilityPrivate, Access: models.AlbumAccessOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"album-nav-01", "album-nav-02"} {
		if err := h.store.AddFileToAlbum(t.Context(), hidden.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	forged := navigation.Link("/f/album-nav-01", "/a/"+hidden.Slug+"#file-album-nav-01")
	if _, body := h.get(forged); strings.Contains(body, `data-photo-navigation`) || strings.Contains(body, "album-nav-02") {
		t.Fatal("a forged origin let the guest browse membership in a private album")
	}
}

func TestPhotoReturnsToAlbumFavoritesAndRecent(t *testing.T) {
	h, owner, album := setupAlbumPage(t)
	client := h.sessionFor(t, owner.ID)
	const id = "navigation-photo"
	seedAlbumPageFile(t, h, owner.ID, id, time.Now().UTC(), models.VisibilityPublic, nil, album)
	if err := h.store.SetFavorite(t.Context(), owner.ID, id, true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		list, label string
	}{
		{"/a/" + album.Slug, "Back to album"},
		{"/favorites?q=navigation", "Back to favorites"},
		{"/recent", "Back to recent photos"},
	} {
		t.Run(tc.list, func(t *testing.T) {
			resp, page := client.get(tc.list)
			m := regexp.MustCompile(`href="(/f/` + id + `\?return_to=[^"]+)"`).FindStringSubmatch(page)
			if resp.StatusCode != http.StatusOK || len(m) != 2 {
				t.Fatalf("no detail link with list context, status %d", resp.StatusCode)
			}
			dest := html.UnescapeString(m[1])
			back := tc.list + "#file-" + id
			resp, page = client.get(dest)
			if resp.StatusCode != http.StatusOK || !strings.Contains(page, `href="`+html.EscapeString(back)+`">`+tc.label) {
				t.Fatalf("photo did not link to %s, status %d", back, resp.StatusCode)
			}
			resp, _ = client.post("/f/"+id+"/favorite", url.Values{"favorite": {"1"}, "return_to": {back}})
			if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != dest {
				t.Fatal("favorite form lost the return position")
			}
		})
	}
	for _, raw := range []string{"/favorites#file-another-photo", "/a/../recent#file-navigation-photo", "//example.test/recent#file-navigation-photo", "/admin#file-navigation-photo"} {
		if result, _ := photoListReturn(navigation.Local(raw), id); result != "" {
			t.Fatalf("accepted unsafe or wrong photo return %q", raw)
		}
	}
}
