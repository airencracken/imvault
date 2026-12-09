// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"imvault/internal/models"
)

// An album's file_count in the API used to count every file in it, including
// a contributor's private uploads the owner is never shown, so the number
// gave them away. It now counts what the caller's own listing holds.
func TestAPIAlbumFileCountCoversOnlyWhatTheCallerMaySee(t *testing.T) {
	h := newHarness(t)
	owner, ownerKey := h.seedRole(t, "alice", models.RoleMember)
	contributor, _ := h.seedRole(t, "bob", models.RoleMember)

	ownerSession := h.sessionFor(t, owner.ID)
	if resp, _ := ownerSession.post("/albums", url.Values{
		"title": {"Raid Night"}, "visibility": {"members"}, "access": {"members"},
	}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create album = %d", resp.StatusCode)
	}
	bob := h.sessionFor(t, contributor.ID)
	contribute(t, bob, "raid-night", "bob-private.jpg", "private")
	shared := contribute(t, bob, "raid-night", "bob-members.jpg", "members")

	resp, raw := h.apiDo(http.MethodGet, "/api/v1/albums/raid-night", ownerKey, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get album = %d", resp.StatusCode)
	}
	var detail apiAlbumDetailJSON
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Files) != 1 || detail.Files[0].ID != shared || detail.FileCount != 1 {
		t.Fatalf("album detail lists %d files and counts %d, want the one members file both ways", len(detail.Files), detail.FileCount)
	}

	_, raw = h.apiDo(http.MethodGet, "/api/v1/albums", ownerKey, nil, "")
	var list struct {
		Albums []apiAlbumJSON `json:"albums"`
	}
	if err := json.Unmarshal(raw, &list); err != nil || len(list.Albums) != 1 || list.Albums[0].FileCount != 1 {
		t.Fatalf("album list counts files the owner cannot see: %s", raw)
	}

	resp, raw = h.apiJSON(http.MethodPatch, "/api/v1/albums/raid-night", ownerKey, map[string]any{"description": "renamed"})
	if resp.StatusCode != http.StatusOK || decodeAlbum(t, raw).FileCount != 1 {
		t.Fatalf("patched album = %d, %s", resp.StatusCode, raw)
	}
}

func manyIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("missing%04d", i)
	}
	return ids
}

func TestAlbumPageAddRefusesMoreThanTheCapAndCountsRepeatsOnce(t *testing.T) {
	h := newHarness(t)
	owner, ownerKey := h.seedRole(t, "alice", models.RoleMember)
	s := h.sessionFor(t, owner.ID)
	if resp, _ := s.post("/albums", url.Values{"title": {"Trip"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create album = %d", resp.StatusCode)
	}
	id := h.uploadOne(ownerKey, "one.png", 8, 8)

	add := func(files []string) string {
		t.Helper()
		resp, _ := s.post("/a/trip/files", url.Values{"files": files})
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("add = %d", resp.StatusCode)
		}
		_, page := s.get(resp.Header.Get("Location"))
		return page
	}
	if page := add([]string{id, id, " " + id + " "}); !strings.Contains(page, "1 file added.") {
		t.Fatalf("a file named three times should be added and counted once")
	}
	if page := add(append(manyIDs(maxAlbumAddFiles), id)); !strings.Contains(page, tooManyAlbumFiles()) {
		t.Fatalf("an oversized add should say what the cap is")
	}
	// Exactly the cap is still accepted.
	if page := add(append(manyIDs(maxAlbumAddFiles-1), id)); strings.Contains(page, tooManyAlbumFiles()) || !strings.Contains(page, "1 file added.") {
		t.Fatalf("an add of exactly %d files was refused", maxAlbumAddFiles)
	}
}

func TestAPIAlbumAddRefusesMoreThanTheCap(t *testing.T) {
	h := newHarness(t)
	_, key := h.seedRole(t, "alice", models.RoleMember)
	id := h.uploadOne(key, "one.png", 8, 8)

	resp, raw := h.apiJSON(http.MethodPost, "/api/v1/albums", key, map[string]any{"title": "Big", "files": append(manyIDs(maxAlbumAddFiles), id)})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "at most") {
		t.Fatalf("create with too many files = %d %s", resp.StatusCode, raw)
	}
	// Refusing came before the album was made.
	_, raw = h.apiDo(http.MethodGet, "/api/v1/albums", key, nil, "")
	if strings.Contains(string(raw), `"Big"`) {
		t.Fatalf("an oversized create still made the album: %s", raw)
	}

	resp, raw = h.apiJSON(http.MethodPost, "/api/v1/albums", key, map[string]any{"title": "Small", "files": []string{id, id}})
	if resp.StatusCode != http.StatusCreated || decodeAlbum(t, raw).FileCount != 1 {
		t.Fatalf("create with a repeated file = %d %s", resp.StatusCode, raw)
	}
	slug := decodeAlbum(t, raw).Slug
	resp, raw = h.apiJSON(http.MethodPost, "/api/v1/albums/"+slug+"/files", key, map[string]any{"files": append(manyIDs(maxAlbumAddFiles), id)})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("add with too many files = %d %s", resp.StatusCode, raw)
	}
}
