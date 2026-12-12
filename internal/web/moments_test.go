// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"imvault/internal/apikeys"
	"imvault/internal/models"
)

func TestMomentsRoutesAndAlbum(t *testing.T) {
	h := newLibraryHarness(t, nil)
	u := h.seedUser("alice")
	other := h.seedUser("tim")
	key := h.seedKey(u.ID, "full", nil)
	me := h.sessionFor(t, u.ID)
	now := time.Date(2025, 1, 1, 23, 30, 0, 0, time.UTC)
	a := takenOn(t, h, key, now)
	b := takenOn(t, h, key, now.Add(time.Hour))
	foreign := takenOn(t, h, h.seedKey(other.ID, "full", nil), now)
	resp, page := me.get("/moments")
	if resp.StatusCode != 200 || !strings.Contains(page, "Create private album") || !strings.Contains(page, a) || !strings.Contains(page, b) || strings.Contains(page, foreign) {
		t.Fatal("missing or leaked moment", resp.StatusCode)
	}
	read := h.seedScopedKey(u.ID, apikeys.ScopeRead)
	get := func(query string) momentResponse {
		resp, raw := h.apiDo("GET", "/api/v1/moments"+query, read, nil, "")
		if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") || jsonKeys(t, raw) != "mode,moments,more,page" || strings.Contains(string(raw), foreign) {
			t.Fatalf("contract: %d %.300s", resp.StatusCode, raw)
		}
		var v momentResponse
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := get(""); len(v.Moments) != 1 || v.Moments[0].Count != 2 || strings.Join(v.Moments[0].Picks, ",") != a+","+b {
		t.Fatal(v)
	}
	if len(get("?mode=day").Moments) != 0 || len(get("?mode=uploads").Moments) != 1 || len(get("?year=2024").Moments) != 0 {
		t.Fatal("incorrect calendar or upload grouping")
	}
	for _, q := range []string{"?page=0", "?page=01", "?page=1000001", "?page=%2B1", "?page=1&page=2", "?page=9999999999999999999", "?mode=days", "?year=202", "?unfiled=false", "?owner=3"} {
		if r, _ := me.get("/moments" + q); r.StatusCode != 400 {
			t.Error(q)
		}
		if r, _ := h.apiDo("GET", "/api/v1/moments"+q, read, nil, ""); r.StatusCode != 400 {
			t.Error("api", q)
		}
	}
	form := url.Values{"title": {"Night walk"}, "files": {a, foreign}}
	if r, _ := me.post("/moments", form); r.StatusCode != 404 {
		t.Fatal("accepted forged membership", r.StatusCode)
	}
	if albums, e := h.store.AlbumsByUser(t.Context(), u.ID); e != nil || len(albums) != 0 {
		t.Fatal("partial album")
	}
	form["files"] = []string{a, b}
	r, _ := me.post("/moments", form)
	if r.StatusCode != 303 || r.Header.Get("Location") != "/a/night-walk" {
		t.Fatal(r.StatusCode, r.Header)
	}
	album, err := h.store.AlbumBySlug(t.Context(), "night-walk")
	if err != nil || album.FileCount != 2 || album.Visibility != models.VisibilityPrivate || len(get("?unfiled=1").Moments) != 0 {
		t.Fatal(album, err)
	}
}
