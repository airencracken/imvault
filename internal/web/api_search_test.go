// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"imvault/internal/apikeys"
	"imvault/internal/models"
	"imvault/internal/store"
)

func (h *harness) search(t *testing.T, key, query string) apiSearchJSON {
	t.Helper()
	resp, body := h.apiDo(http.MethodGet, "/api/v1/search?"+query, key, nil, "")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatal(query, resp.StatusCode, resp.Header, string(body))
	}
	var out apiSearchJSON
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil || out.Items == nil {
		t.Fatal(err, string(body))
	}
	return out
}

func (h *harness) album(t *testing.T, owner int64, title, description string, visibility models.Visibility, files ...string) *models.Album {
	t.Helper()
	album, err := h.store.CreateAlbum(t.Context(), owner, store.AlbumInput{Title: title, Description: description, Visibility: visibility})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range files {
		if err := h.store.AddFileToAlbum(t.Context(), album.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	return album
}

func kinds(found apiSearchJSON) string {
	var out []string
	for _, item := range found.Items {
		out = append(out, item.Kind+" "+item.ID)
	}
	return strings.Join(out, ", ")
}

func TestAPISearchContract(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("alex")
	key := h.seedKey(owner.ID, "full", nil)
	if _, body := h.apiDo(http.MethodGet, "/api/v1/search?q=lake", key, nil, ""); strings.Join(strings.Fields(string(body)), "") != `{"items":[],"more":false}` {
		t.Fatal("empty", string(body))
	}
	var files []string
	for i := range 4 {
		id := h.uploadOne(key, fmt.Sprintf("Lake-%d.png", i), 20+i, 10)
		if _, err := h.store.DB().Exec("UPDATE files SET created_at=?,description='First <b>swim</b>\n\u202eever' WHERE id=?", 1000+i, id); err != nil {
			t.Fatal(err)
		}
		files = append(files, id)
	}
	if _, err := h.store.DB().Exec("UPDATE blobs SET taken_at='2026-08-01T18:20:00' WHERE sha256=(SELECT sha256 FROM files WHERE id=?)", files[3]); err != nil {
		t.Fatal(err)
	}
	album := h.album(t, owner.ID, "LAKE weekend", "", models.VisibilityPrivate, files[0], files[1])
	h.album(t, owner.ID, "Cabin", "By the lake", models.VisibilityPrivate)
	h.album(t, owner.ID, "Garden", "", models.VisibilityPrivate, files[2])

	found := h.search(t, key, "q=+lake+")
	if len(found.Items) != 6 || found.More {
		t.Fatalf("%+v", found)
	}
	var weekend apiSearchItemJSON
	for _, item := range found.Items[:2] {
		if item.Kind != "album" || item.From != "alex" || item.Files == nil {
			t.Errorf("albums come first: %+v", item)
		}
		if item.ID == album.Slug {
			weekend = item
		}
	}
	if weekend.About != "LAKE weekend" || *weekend.Files != 2 || !strings.Contains(weekend.ThumbURL, "/thumb?v=") {
		t.Errorf("%+v", weekend)
	}
	photo := found.Items[2]
	if photo.Kind != "photo" || photo.ID != files[3] || photo.About != "Lake-3.png" || photo.Text != "First <b>swim</b> ever" || photo.Taken != "2026-08-01" ||
		photo.At.Unix() != 1003 || !strings.Contains(photo.ThumbURL, "/f/"+files[3]+"/thumb?v=") || photo.Files != nil {
		t.Errorf("%+v", photo)
	}
	if found.Items[3].Taken != "" {
		t.Errorf("a file without a camera date has one: %+v", found.Items[3])
	}
	thumb, err := url.Parse(photo.ThumbURL)
	if err != nil {
		t.Fatal(err)
	}
	if resp, _ := h.apiDo(http.MethodGet, thumb.RequestURI(), key, nil, ""); resp.StatusCode != http.StatusOK {
		t.Error("the thumbnail", resp.StatusCode)
	}

	// Albums leave half the room for files, and take what files leave.
	for limit, want := range map[int]int{1: 1, 2: 1, 3: 2, 4: 2} {
		found = h.search(t, key, fmt.Sprintf("q=lake&limit=%d", limit))
		if got := strings.Count(kinds(found), "album"); got != want || len(found.Items) != limit || !found.More {
			t.Errorf("limit %d: %s, more %t", limit, kinds(found), found.More)
		}
	}
	h.album(t, owner.ID, "Lake one", "", models.VisibilityPrivate)
	if found = h.search(t, key, "q=lake&limit=4"); strings.Count(kinds(found), "album") != 2 || !found.More {
		t.Errorf("three albums and four files in four places: %s", kinds(found))
	}
	if found = h.search(t, key, "q=lake&limit=7"); len(found.Items) != 7 || found.More {
		t.Errorf("exact limit: %s", kinds(found))
	}

	for _, query := range []string{"", "q=", "q=+", "q=a&q=b", "q=a&limit=0", "q=a&limit=21", "q=a&limit=02", "q=a&limit=1&limit=1", "q=%zz", "limit=2",
		"q=a&tag=x", "q=a&user=2", "q=a&offset=1", "q=a%00b", "q=%ff", "q=" + strings.Repeat("x", apiSearchLength+1)} {
		if resp, _ := h.apiDo(http.MethodGet, "/api/v1/search?"+query, key, nil, ""); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%q: %d", query, resp.StatusCode)
		}
	}
	for _, query := range []string{"%", "_", "' OR 1=1 --", `\`, "*"} {
		if found := h.search(t, key, "q="+url.QueryEscape(query)); len(found.Items) != 0 {
			t.Errorf("%q is not literal: %s", query, kinds(found))
		}
	}
	if resp, _ := h.apiDo(http.MethodGet, "/api/v1/search?q=lake", "", nil, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Error("no key", resp.StatusCode)
	}
	if resp, _ := h.apiDo(http.MethodPost, "/api/v1/search?q=lake", key, nil, ""); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Error("POST", resp.StatusCode)
	}
}

// A key finds what its owner's gallery search and albums page show, and
// nothing private, trashed or expired.
func TestAPISearchPrivacy(t *testing.T) {
	h := newHarness(t)
	alex, sam := h.seedUser("alex"), h.seedUser("sam")
	alexKey, samKey := h.seedKey(alex.ID, "full", nil), h.seedKey(sam.ID, "full", nil)
	mine := h.uploadOne(alexKey, "lake-mine.png", 11, 10)
	trashed := h.uploadOne(alexKey, "lake-trashed.png", 12, 10)
	expired := h.uploadOne(alexKey, "lake-expired.png", 13, 10)
	shared := h.uploadOne(alexKey, "lake-secret.png", 14, 10)
	h.album(t, alex.ID, "Lake, only me", "", models.VisibilityPrivate, mine)
	open := h.album(t, alex.ID, "Lake, everyone", "", models.VisibilityMembers, mine, shared)
	for query, id := range map[string]string{
		"UPDATE files SET trashed_at=1 WHERE id=?":            trashed,
		"UPDATE files SET expires_at=1 WHERE id=?":            expired,
		"UPDATE files SET visibility='private' WHERE id=?":    shared,
		"UPDATE files SET visibility='members' WHERE id=?":    mine,
		"UPDATE albums SET cover_file_id=? WHERE title<>'x' ": shared,
	} {
		if _, err := h.store.DB().Exec(query, id); err != nil {
			t.Fatal(query, err)
		}
	}
	if got := h.search(t, alexKey, "q=lake"); len(got.Items) != 4 || strings.Contains(kinds(got), trashed) || strings.Contains(kinds(got), expired) {
		t.Error("alex finds", kinds(got))
	}
	got := h.search(t, samKey, "q=lake")
	if kinds(got) != "album "+open.Slug || got.Items[0].From != "alex" || *got.Items[0].Files != 1 || strings.Contains(got.Items[0].ThumbURL, shared) || !strings.Contains(got.Items[0].ThumbURL, mine) {
		t.Errorf("sam finds %+v", got)
	}
	own, _ := h.sessionFor(t, sam.ID).get("/albums")
	if own.StatusCode != http.StatusOK {
		t.Fatal(own.StatusCode)
	}
	if _, page := h.sessionFor(t, sam.ID).get("/albums"); !strings.Contains(page, "Lake, everyone") || strings.Contains(page, "only me") {
		t.Error("the albums page and the search disagree")
	}
}

func TestAPISearchDoesNotWidenOlderKeys(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("alex")
	key := h.seedKey(owner.ID, "older", nil)
	h.uploadOne(key, "lake.png", 11, 10)
	if _, err := h.store.DB().Exec("UPDATE api_keys SET terms=1"); err != nil {
		t.Fatal(err)
	}
	resp, body := h.apiDo(http.MethodGet, "/api/v1/search?q=lake", key, nil, "")
	var refusal struct{ Error, Message string }
	if err := json.Unmarshal(body, &refusal); err != nil || resp.StatusCode != http.StatusForbidden || refusal.Error != "approval_needed" || refusal.Message == "" ||
		strings.Contains(string(body), "lake") || resp.Header.Get("WWW-Authenticate") != "" || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatal("an older key", resp.StatusCode, string(body), err)
	}
	if resp, body := h.apiDo(http.MethodGet, "/api/v1/files?q=lake", key, nil, ""); resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "lake.png") {
		t.Fatal("an older key lost its own files", resp.StatusCode)
	}
	keys, err := h.store.APIKeysByUser(t.Context(), owner.ID)
	if err != nil || len(keys) != 1 || !strings.HasSuffix(keys[0].ScopeLabels(), " (no search)") {
		t.Fatal("the key list overstates an older key", err)
	}
	if newer := h.seedKey(owner.ID, "newer", nil); len(h.search(t, newer, "q=lake").Items) != 1 {
		t.Fatal("a newer key does not search")
	}
	keys, err = h.store.APIKeysByUser(t.Context(), owner.ID)
	if err != nil || strings.Contains(keys[0].ScopeLabels(), "search") {
		t.Fatal("the key list understates a newer key", err)
	}
	read, _ := apikeys.Scopes.Lookup(apikeys.ScopeRead)
	for _, words := range []string{"Search your photos", "every album you can see", "including ones other people share"} {
		if !strings.Contains(read.Description, words) {
			t.Errorf("the approval does not mention %q", words)
		}
	}
}

// No log line has the words of a search, even when the search fails.
func TestAPISearchLeavesNoTrace(t *testing.T) {
	h := newHarness(t)
	var log bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	owner := h.seedUser("alex")
	key := h.seedKey(owner.ID, "full", nil)
	session := h.sessionFor(t, owner.ID)
	ask := func() {
		for _, query := range []string{"q=zanzibar", "q=zanzibar&limit=99", "q=zanzibar%00", "q=zanzibar&q=zanzibar"} {
			h.apiDo(http.MethodGet, "/api/v1/search?"+query, key, nil, "")
			session.get("/gallery?" + query)
		}
	}
	ask()
	if _, err := h.store.DB().Exec("ALTER TABLE file_tags RENAME TO gone"); err != nil {
		t.Fatal(err)
	}
	if resp, body := h.apiDo(http.MethodGet, "/api/v1/search?q=zanzibar", key, nil, ""); resp.StatusCode != http.StatusInternalServerError || strings.Contains(string(body), "zanzibar") {
		t.Fatal("broken database", resp.StatusCode, string(body))
	}
	ask()
	h.server.Close()
	if !strings.Contains(log.String(), "api: search files") {
		t.Fatal("the failure was not logged")
	}
	if strings.Contains(strings.ToLower(log.String()), "zanzibar") {
		t.Error("the log has the search:", log.String())
	}
}
