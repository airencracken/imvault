package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/comfylib/navigation"
	"imvault/internal/models"
)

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
