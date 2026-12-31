// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestLibraryNavigationAndSearchStates(t *testing.T) {
	h := newLibraryHarness(t, nil)
	user := h.seedUser("reader")
	member := h.sessionFor(t, user.ID)
	for _, path := range []string{"/recent", "/gallery", "/albums", "/favorites", "/tags", "/duplicates", "/trash"} {
		t.Run(path, func(t *testing.T) {
			resp, page := member.get(path)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("page returned %d", resp.StatusCode)
			}
			if !strings.Contains(page, `aria-label="Browse library"`) ||
				!strings.Contains(page, `href="`+path+`" aria-current="page"`) ||
				!strings.Contains(page, `>Your gallery</a>`) {
				t.Fatal("library navigation has no labeled current page or direct gallery link")
			}
		})
	}
	_, empty := member.get("/gallery")
	if !strings.Contains(empty, "You have not uploaded anything yet.") || strings.Contains(empty, `id="bulk-toggle"`) {
		t.Fatal("empty gallery should show its empty state without selection controls")
	}
	_, filtered := member.get("/gallery?q=missing%26%22%3Cphoto%3E")
	if !strings.Contains(filtered, "Nothing found for “missing&amp;&#34;&lt;photo&gt;”. Try other words.") ||
		strings.Contains(filtered, "You have not uploaded anything yet.") ||
		!strings.Contains(filtered, `value="missing&amp;&#34;&lt;photo&gt;"`) {
		t.Fatal("filtered gallery should show a distinct empty state and escape the search field")
	}
}

func TestGalleryPutsContentBeforeForms(t *testing.T) {
	h := newHarness(t)
	alice := h.seedUser("alice")
	owner := h.sessionFor(t, alice.ID)
	h.uploadOne(h.seedKey(alice.ID, "test", nil), "photo.png", 20, 20)

	resp, page := owner.get("/gallery")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("gallery = %d", resp.StatusCode)
	}
	panel := strings.Index(page, `<details class="panel stack bulk-panel" id="bulk-panel">`)
	if panel < 0 {
		t.Fatal("the organize panel is not a collapsed disclosure")
	}
	form := strings.Index(page, `<form id="bulk-tags"`)
	if form < panel {
		t.Fatal("the organize form is not inside its disclosure")
	}
	if !strings.Contains(page, `id="bulk-toggle" type="button" aria-expanded="false"`) ||
		!strings.Contains(page, `id="gallery-photos">`) {
		t.Fatal("gallery does not have a separate progressive selection control")
	}
	// The search row stays visible; sorting and dates wait behind a disclosure.
	search := strings.Index(page, `id="library-search"`)
	more := strings.Index(page, `<details class="library-more">`)
	if search < 0 || more < 0 || search > more || strings.Index(page, `name="year"`) < more {
		t.Fatal("filters are not collapsed behind one search row")
	}

	_, filtered := owner.get("/gallery?sort=taken")
	if !strings.Contains(filtered, `<details class="library-more" open>`) {
		t.Error("active date filters are hidden behind a closed disclosure")
	}
	_, hostile := owner.get("/gallery?q=%22%3E%3Cscript%3Ealert(1)%3C/script%3E&year=%3Cb%3E")
	if strings.Contains(hostile, "<script>alert(1)</script>") {
		t.Error("the search query was rendered unescaped")
	}
}

func TestAlbumsListComesBeforeTheNewAlbumForm(t *testing.T) {
	h := newHarness(t)
	alice := h.seedUser("alice")
	owner := h.sessionFor(t, alice.ID)

	_, empty := owner.get("/albums")
	if !strings.Contains(empty, `<details class="panel album-disclosure new-album" open>`) {
		t.Error("with no albums the new album form should start open")
	}
	if resp, _ := owner.post("/albums", url.Values{"title": {"Trip"}, "visibility": {"members"}, "access": {"owner"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create album = %d", resp.StatusCode)
	}
	_, page := owner.get("/albums")
	list := strings.Index(page, `<h2 id="your-albums">Your albums</h2>`)
	form := strings.Index(page, `<details class="panel album-disclosure new-album">`)
	if list < 0 || form < 0 || list > form {
		t.Fatalf("Your albums (%d) does not come before a closed New album disclosure (%d)", list, form)
	}
}
