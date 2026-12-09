// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"imvault/internal/apikeys"
)

// distinctSize makes every fixture a different image. Storage is content
// addressed, so identical images would share one blob and one capture date.
var distinctSize atomic.Int64

// takenOn uploads a real image, so its thumbnail exists, and dates it.
func takenOn(t *testing.T, h *harness, key string, at time.Time) string {
	t.Helper()
	id := h.uploadOne(key, "photo.png", 6+int(distinctSize.Add(1)), 6)
	file, err := h.store.FileByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB().ExecContext(t.Context(), `UPDATE blobs SET taken_at = ? WHERE sha256 = ?`,
		at.Format("2006-01-02T15:04:05"), file.SHA256); err != nil {
		t.Fatal(err)
	}
	return id
}

func jsonKeys(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

type onThisDayBody struct {
	Enabled bool   `json:"enabled"`
	Date    string `json:"date"`
	Items   []struct {
		ID       string `json:"id"`
		TakenAt  string `json:"taken_at"`
		YearsAgo int    `json:"years_ago"`
		ThumbURL string `json:"thumb_url"`
	} `json:"items"`
}

func TestAPIOnThisDayListsOnlyTheOwnersEarlierYears(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("memories")
	other := h.seedUser("stranger")
	full := h.seedKey(owner.ID, "full", nil)
	otherKey := h.seedKey(other.ID, "full", nil)
	today := time.Now().UTC()

	two := takenOn(t, h, full, today.AddDate(-2, 0, 0))
	five := takenOn(t, h, full, today.AddDate(-5, 0, 0))
	takenOn(t, h, full, today)                       // this year is not a memory
	takenOn(t, h, full, today.AddDate(-1, 0, 3))     // another day
	takenOn(t, h, otherKey, today.AddDate(-3, 0, 0)) // somebody else's

	read := h.seedScopedKey(owner.ID, apikeys.ScopeRead)
	resp, raw := h.apiDo(http.MethodGet, "/api/v1/on-this-day", read, nil, "")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatalf("on this day: %d %q %s", resp.StatusCode, resp.Header.Get("Cache-Control"), raw)
	}
	if got := jsonKeys(t, raw); got != "date,enabled,items" {
		t.Fatalf("top-level fields %s", got)
	}
	var body onThisDayBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if !body.Enabled || body.Date != today.Format("2006-01-02") || len(body.Items) != 2 {
		t.Fatalf("body %+v", body)
	}
	var items []json.RawMessage
	var envelope struct{ Items []json.RawMessage }
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	items = envelope.Items
	if got := jsonKeys(t, items[0]); got != "id,taken_at,thumb_url,years_ago" {
		t.Fatalf("item fields %s", got)
	}
	if body.Items[0].ID != two || body.Items[0].YearsAgo != 2 || body.Items[1].ID != five || body.Items[1].YearsAgo != 5 {
		t.Fatalf("items %+v", body.Items)
	}
	if !strings.HasPrefix(body.Items[0].TakenAt, today.AddDate(-2, 0, 0).Format("2006-01-02")) {
		t.Fatalf("taken_at %q", body.Items[0].TakenAt)
	}
	for _, item := range body.Items {
		thumb, err := url.Parse(item.ThumbURL)
		if err != nil || thumb.Path != "/f/"+item.ID+"/thumb" {
			t.Fatalf("thumb_url %q", item.ThumbURL)
		}
		resp, _ := h.apiDo(http.MethodGet, thumb.RequestURI(), read, nil, "")
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/") {
			t.Fatalf("thumbnail with the same key: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	// The stranger's key sees only the stranger's memory.
	_, raw = h.apiDo(http.MethodGet, "/api/v1/on-this-day", otherKey, nil, "")
	if err := json.Unmarshal(raw, &body); err != nil || len(body.Items) != 1 || body.Items[0].YearsAgo != 3 {
		t.Fatalf("stranger: %s", raw)
	}
}

func TestAPIOnThisDayRespectsThePreference(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("private-memories")
	full := h.seedKey(owner.ID, "full", nil)
	takenOn(t, h, full, time.Now().UTC().AddDate(-1, 0, 0))
	if err := h.store.SetOnThisDay(t.Context(), owner.ID, false); err != nil {
		t.Fatal(err)
	}
	read := h.seedScopedKey(owner.ID, apikeys.ScopeRead)
	resp, raw := h.apiDo(http.MethodGet, "/api/v1/on-this-day", read, nil, "")
	var body onThisDayBody
	if err := json.Unmarshal(raw, &body); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	if body.Enabled || body.Items == nil || len(body.Items) != 0 || !strings.Contains(string(raw), `"items": []`) {
		t.Fatalf("turned off but got %s", raw)
	}
	if err := h.store.SetOnThisDay(t.Context(), owner.ID, true); err != nil {
		t.Fatal(err)
	}
	_, raw = h.apiDo(http.MethodGet, "/api/v1/on-this-day", read, nil, "")
	if err := json.Unmarshal(raw, &body); err != nil || !body.Enabled || len(body.Items) != 1 {
		t.Fatalf("turned back on but got %s", raw)
	}
}

// "Today" is the owner's own calendar date. Whatever the hour, one of these
// two zones is on a different date from UTC, so the test always checks a
// zone where the answer differs.
func TestAPIOnThisDayUsesTheOwnersTimezone(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("far-away")
	full := h.seedKey(owner.ID, "full", nil)
	now := time.Now()
	var zone *time.Location
	for _, name := range []string{"Pacific/Kiritimati", "Pacific/Pago_Pago"} {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Skip("timezone data is not available")
		}
		if now.In(loc).Format("01-02") != now.UTC().Format("01-02") {
			zone = loc
		}
	}
	if zone == nil {
		t.Fatal("neither zone differs from UTC; the clock is wrong")
	}
	if err := h.store.SetTimezone(t.Context(), owner.ID, zone.String()); err != nil {
		t.Fatal(err)
	}
	local := now.In(zone)
	mine := takenOn(t, h, full, time.Date(local.Year()-4, local.Month(), local.Day(), 12, 0, 0, 0, time.UTC))
	utc := now.UTC()
	takenOn(t, h, full, time.Date(utc.Year()-4, utc.Month(), utc.Day(), 12, 0, 0, 0, time.UTC))

	_, raw := h.apiDo(http.MethodGet, "/api/v1/on-this-day", h.seedScopedKey(owner.ID, apikeys.ScopeRead), nil, "")
	var body onThisDayBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Date != local.Format("2006-01-02") || len(body.Items) != 1 || body.Items[0].ID != mine {
		t.Fatalf("in %s on %s got %s", zone, local.Format("2006-01-02"), raw)
	}
}

type collageBody struct {
	Title     string `json:"title"`
	Slug      string `json:"slug"`
	FileCount int    `json:"file_count"`
	More      int    `json:"more"`
	Tiles     []struct {
		ThumbURL string `json:"thumb_url"`
	} `json:"tiles"`
}

func TestAPIAlbumCollage(t *testing.T) {
	h := newHarness(t)
	admin := h.provisionAdmin("boss")
	owner := h.seedUser("collector")
	full := h.seedKey(owner.ID, "full", nil)
	resp, raw := h.apiJSON(http.MethodPost, "/api/v1/albums", full, map[string]any{"title": "Garden", "visibility": "private"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create album: %d %s", resp.StatusCode, raw)
	}
	album := decodeAlbum(t, raw)
	var ids []string
	for i := 0; i < 6; i++ {
		ids = append(ids, h.uploadOne(full, fmt.Sprintf("p%d.png", i), 6+i, 6))
	}
	if resp, raw := h.apiJSON(http.MethodPost, "/api/v1/albums/"+album.Slug+"/files", full, map[string]any{"files": ids}); resp.StatusCode != http.StatusOK {
		t.Fatalf("add files: %d %s", resp.StatusCode, raw)
	}
	if err := h.store.SetAlbumCover(t.Context(), album.ID, ids[0]); err != nil {
		t.Fatal(err)
	}

	read := h.seedScopedKey(owner.ID, apikeys.ScopeRead)
	for _, ref := range []string{album.Slug, strconv.FormatInt(album.ID, 10)} {
		resp, raw := h.apiDo(http.MethodGet, "/api/v1/albums/"+ref+"/collage", read, nil, "")
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Cache-Control"), "no-store") {
			t.Fatalf("collage %s: %d %s", ref, resp.StatusCode, raw)
		}
		if got := jsonKeys(t, raw); got != "file_count,more,slug,tiles,title" {
			t.Fatalf("fields %s", got)
		}
		var body collageBody
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if body.Title != "Garden" || body.Slug != album.Slug || body.FileCount != 6 || len(body.Tiles) != 4 || body.More != 2 {
			t.Fatalf("collage %+v", body)
		}
		first, err := url.Parse(body.Tiles[0].ThumbURL)
		if err != nil || first.Path != "/f/"+ids[0]+"/thumb" {
			t.Fatalf("the pinned cover does not lead: %q", body.Tiles[0].ThumbURL)
		}
		for _, tile := range body.Tiles {
			u, _ := url.Parse(tile.ThumbURL)
			if resp, _ := h.apiDo(http.MethodGet, u.RequestURI(), read, nil, ""); resp.StatusCode != http.StatusOK {
				t.Fatalf("tile %s with the read key: %d", u, resp.StatusCode)
			}
		}
	}

	// Somebody else's album is missing, even to an administrator's key, and
	// a stranger learns nothing about whether it exists.
	stranger := h.seedUser("stranger")
	for name, key := range map[string]string{
		"stranger": h.seedScopedKey(stranger.ID, apikeys.ScopeRead),
		"admin":    h.seedScopedKey(admin.ID, apikeys.ScopeRead),
	} {
		resp, raw := h.apiDo(http.MethodGet, "/api/v1/albums/"+album.Slug+"/collage", key, nil, "")
		if resp.StatusCode != http.StatusNotFound || strings.Contains(string(raw), "Garden") {
			t.Errorf("%s: %d %s", name, resp.StatusCode, raw)
		}
		missing, _ := h.apiDo(http.MethodGet, "/api/v1/albums/no-such-album/collage", key, nil, "")
		if missing.StatusCode != resp.StatusCode {
			t.Errorf("%s: a missing album answers %d but another member's %d", name, missing.StatusCode, resp.StatusCode)
		}
	}
	for _, ref := range []string{"%2e%2e", "' OR 1=1 --", strings.Repeat("a", 4096), "-1", "0"} {
		if resp, _ := h.apiDo(http.MethodGet, "/api/v1/albums/"+url.PathEscape(ref)+"/collage", read, nil, ""); resp.StatusCode != http.StatusNotFound {
			t.Errorf("ref %q: %d", ref, resp.StatusCode)
		}
	}
}

func TestAPIAlbumCollageOfAnEmptyAlbum(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("empty")
	full := h.seedKey(owner.ID, "full", nil)
	_, raw := h.apiJSON(http.MethodPost, "/api/v1/albums", full, map[string]any{"title": "Nothing yet"})
	album := decodeAlbum(t, raw)
	_, raw = h.apiDo(http.MethodGet, "/api/v1/albums/"+album.Slug+"/collage", h.seedScopedKey(owner.ID, apikeys.ScopeRead), nil, "")
	if !strings.Contains(string(raw), `"tiles": []`) || !strings.Contains(string(raw), `"file_count": 0`) {
		t.Fatalf("empty album: %s", raw)
	}
}

// The existing preview stays a public-albums-only summary, and a read-only
// key may use it.
func TestAPIAlbumPreviewWithAReadOnlyKey(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("previewer")
	full := h.seedKey(owner.ID, "full", nil)
	_, raw := h.apiJSON(http.MethodPost, "/api/v1/albums", full, map[string]any{"title": "Open", "visibility": "public"})
	public := decodeAlbum(t, raw)
	_, raw = h.apiJSON(http.MethodPost, "/api/v1/albums", full, map[string]any{"title": "Closed", "visibility": "private"})
	private := decodeAlbum(t, raw)
	read := h.seedScopedKey(owner.ID, apikeys.ScopeRead)
	if resp, raw := h.apiDo(http.MethodGet, "/api/v1/albums/"+public.Slug+"/preview", read, nil, ""); resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"title": "Open"`) {
		t.Fatalf("public preview: %d %s", resp.StatusCode, raw)
	}
	if resp, _ := h.apiDo(http.MethodGet, "/api/v1/albums/"+private.Slug+"/preview", read, nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("private preview: %d", resp.StatusCode)
	}
	upload := h.seedScopedKey(owner.ID, apikeys.ScopeUpload)
	if resp, _ := h.apiDo(http.MethodGet, "/api/v1/albums/"+public.Slug+"/preview", upload, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("upload-only preview: %d", resp.StatusCode)
	}
}
