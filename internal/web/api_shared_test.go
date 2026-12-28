// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"imvault/internal/apikeys"
	"imvault/internal/models"
)

// The week the tests ask about.
const (
	paperWeek  = "from=2026-12-20T08:00:00Z&until=2026-12-27T08:00:00Z"
	paperStart = int64(1797753600)
	paperEnd   = int64(1798358400)
)

func (h *harness) shared(t *testing.T, key, query string) apiSharedJSON {
	t.Helper()
	resp, body := h.apiDo(http.MethodGet, "/api/v1/shared?"+query, key, nil, "")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatal(query, resp.StatusCode, resp.Header, string(body))
	}
	var out apiSharedJSON
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil || out.Items == nil {
		t.Fatal(err, string(body))
	}
	return out
}

func sharedIDs(list apiSharedJSON) string {
	var out []string
	for _, item := range list.Items {
		out = append(out, item.ID)
	}
	return strings.Join(out, " ")
}

func TestAPISharedContract(t *testing.T) {
	h := newHarness(t)
	alex, sam := h.seedUser("alex"), h.seedUser("sam")
	alexKey, samKey := h.seedKey(alex.ID, "full", nil), h.seedKey(sam.ID, "full", nil)
	if _, body := h.apiDo(http.MethodGet, "/api/v1/shared?"+paperWeek, samKey, nil, ""); strings.Join(strings.Fields(string(body)), "") != `{"items":[],"more":false}` {
		t.Fatal("empty", string(body))
	}
	set := func(id string, at int64, visibility string) {
		t.Helper()
		if _, err := h.store.DB().Exec("UPDATE files SET created_at=?,visibility=?,description='First <b>swim</b>\n\u202eever' WHERE id=?", at, visibility, id); err != nil {
			t.Fatal(err)
		}
	}
	var files []string
	for i := range 3 {
		files = append(files, h.uploadOne(alexKey, fmt.Sprintf("IMG_%d.png", i), 20+i, 10))
		set(files[i], paperStart+1+int64(i), "members")
	}
	own := h.uploadOne(samKey, "sam.png", 30, 10)
	set(own, paperStart, "public")
	album := h.album(t, alex.ID, "Lake weekend", "", models.VisibilityMembers, files[2])
	h.album(t, alex.ID, "Secret surprise", "", models.VisibilityPrivate, files...)
	if _, err := h.store.DB().Exec("UPDATE files SET rotation=90 WHERE id=?", files[2]); err != nil {
		t.Fatal(err)
	}

	// People take turns: sam's one photo comes before alex's second.
	list := h.shared(t, samKey, paperWeek)
	if want := strings.Join([]string{files[2], own, files[1], files[0]}, " "); sharedIDs(list) != want || list.More {
		t.Fatalf("%s, want %s", sharedIDs(list), want)
	}
	first := list.Items[0]
	if first.Kind != "photo" || first.From != "alex" || first.Text != "First <b>swim</b> ever" || first.Group != "Lake weekend" || first.Album != album.Slug ||
		first.Width != 10 || first.Height != 22 || first.At.Unix() != paperStart+3 {
		t.Errorf("%+v", first)
	}
	if list.Items[2].Group != "" {
		t.Error("a private album is named:", list.Items[2].Group)
	}
	raw, _ := json.Marshal(list)
	for _, words := range []string{"IMG_", "Secret", "views", "size"} {
		if strings.Contains(string(raw), words) {
			t.Errorf("the list carries %q", words)
		}
	}
	thumb, err := url.Parse(first.ThumbURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{thumb.RequestURI(), "/f/" + first.ID + "/preview"} {
		if resp, _ := h.apiDo(http.MethodGet, address, samKey, nil, ""); resp.StatusCode != http.StatusOK {
			t.Error(address, resp.StatusCode)
		}
	}
	if list = h.shared(t, samKey, paperWeek+"&limit=3"); sharedIDs(list) != files[2]+" "+own+" "+files[1] || !list.More {
		t.Error("limit", sharedIDs(list), list.More)
	}
	if list = h.shared(t, samKey, paperWeek+"&limit=2"); sharedIDs(list) != files[2]+" "+own || !list.More {
		t.Error("two places for two people", sharedIDs(list), list.More)
	}
	if list = h.shared(t, samKey, paperWeek+"&limit=4"); len(list.Items) != 4 || list.More {
		t.Error("exact limit", sharedIDs(list), list.More)
	}
	set(own, paperEnd, "public")
	set(files[0], paperStart-1, "members")
	if list = h.shared(t, samKey, paperWeek); sharedIDs(list) != files[2]+" "+files[1] {
		t.Error("another week's photos", sharedIDs(list))
	}
	if resp, _ := h.apiDo(http.MethodGet, "/api/v1/shared?from=2026-12-20", samKey, nil, ""); resp.StatusCode != http.StatusBadRequest {
		t.Error("a bad request", resp.StatusCode)
	}
	if resp, _ := h.apiDo(http.MethodGet, "/api/v1/shared?"+paperWeek, "", nil, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Error("no key", resp.StatusCode)
	}
}

// Only what is shared with every member is listed, and only to a key whose
// owner approved it.
func TestAPISharedPrivacy(t *testing.T) {
	h := newHarness(t)
	alex, sam := h.seedUser("alex"), h.seedUser("sam")
	alexKey, samKey := h.seedKey(alex.ID, "full", nil), h.seedKey(sam.ID, "full", nil)
	for i, change := range []string{"visibility='private'", "trashed_at=1", "expires_at=1", "user_id=NULL"} {
		id := h.uploadOne(alexKey, fmt.Sprintf("%d.png", i), 20+i, 10)
		if _, err := h.store.DB().Exec("UPDATE files SET visibility='members',created_at=? WHERE id=?", paperStart, id); err != nil {
			t.Fatal(err)
		}
		if list := h.shared(t, samKey, paperWeek); sharedIDs(list) != id {
			t.Fatal(change, "before:", sharedIDs(list))
		}
		if _, err := h.store.DB().Exec("UPDATE files SET "+change+" WHERE id=?", id); err != nil {
			t.Fatal(change, err)
		}
		for _, key := range []string{samKey, alexKey} {
			if list := h.shared(t, key, paperWeek); len(list.Items) != 0 {
				t.Errorf("%s is listed", change)
			}
		}
	}
	if _, err := h.store.DB().Exec("UPDATE api_keys SET terms=1"); err != nil {
		t.Fatal(err)
	}
	resp, body := h.apiDo(http.MethodGet, "/api/v1/shared?"+paperWeek, samKey, nil, "")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "approval_needed") {
		t.Error("an older key", resp.StatusCode, string(body))
	}
	if read, _ := apikeys.Scopes.Lookup(apikeys.ScopeRead); !strings.Contains(read.Description, "See the photos and clips members share with everyone, with their descriptions, who added them and, where the owner shows it, when they were taken") {
		t.Error("the approval does not mention the list:", read.Description)
	}
}

// The caller says when, exactly and within a week or so; anything else is
// refused rather than guessed at.
func TestSharedWindow(t *testing.T) {
	t.Parallel()
	const ends = "from=2026-12-20T08:00:00Z&until=2026-12-27T08:00:00Z"
	for query, limit := range map[string]int{ends: 20, ends + "&limit=1": 1, "limit=20&" + ends: 20, ends + "&by=taken": 20,
		"from=2026-10-25T00:00:00%2B01:00&until=2026-11-01T00:00:00Z": 20, "from=2026-12-20T00:00:00Z&until=2026-12-28T00:00:00Z": 20} {
		if from, until, got, taken, ok := sharedWindow(query); !ok || got != limit || taken != strings.Contains(query, "by=taken") || !until.After(from) {
			t.Errorf("%s: %v %v %d %t", query, from, until, got, ok)
		}
	}
	for _, query := range []string{"", "from=2026-12-20T08:00:00Z", "until=2026-12-20T08:00:00Z", ends + "&from=2026-12-20T08:00:00Z", ends + "&until=2026-12-27T08:00:00Z",
		ends + "&limit=0", ends + "&limit=21", ends + "&limit=02", ends + "&limit=", ends + "&limit=1&limit=1", ends + "&user=2", ends + "&page=2", ends + "&%zz", ends + "&by=", ends + "&by=uploaded", ends + "&by=taken&by=taken",
		"from=2026-12-20&until=2026-12-27", "from=1&until=2", "from=2026-12-27T08:00:00Z&until=2026-12-20T08:00:00Z", "from=2026-12-20T08:00:00Z&until=2026-12-20T08:00:00Z",
		"from=2026-12-20T00:00:00Z&until=2026-12-28T00:00:01Z", "from=1999-12-28T00:00:00Z&until=1999-12-31T00:00:00Z", "from=0001-01-01T00:00:00Z&until=9999-01-01T00:00:00Z"} {
		if _, _, _, _, ok := sharedWindow(query); ok {
			t.Errorf("%q was accepted", query)
		}
	}
}

func FuzzSharedWindow(f *testing.F) {
	f.Add("from=2026-12-20T08:00:00Z&until=2026-12-27T08:00:00Z&limit=3")
	f.Add("from=0000-01-01T00:00:00Z&until=9999-12-31T23:59:59-23:59")
	f.Fuzz(func(t *testing.T, query string) {
		from, until, limit, _, ok := sharedWindow(query)
		if ok && (!until.After(from) || until.Sub(from) > sharedSpan || limit < 1 || limit > sharedMax || from.Year() < 2000) {
			t.Fatal(query, from, until, limit)
		}
	})
}

// by=taken goes by the camera's clock, and tells nothing about a photo whose
// owner hides its camera details, not even to the owner's own paper.
func TestAPISharedByCameraDate(t *testing.T) {
	h := newHarness(t)
	alex, sam := h.seedUser("alex"), h.seedUser("sam")
	alexKey, samKey := h.seedKey(alex.ID, "full", nil), h.seedKey(sam.ID, "full", nil)
	const week = "from=2024-12-22T00:00:00-06:00&until=2024-12-29T00:00:00-06:00&by=taken"
	files := map[string]string{}
	for i, taken := range []string{"2024-12-21T23:59:59", "2024-12-22T00:00:00", "2024-12-28T23:59:59", "2024-12-29T00:00:00", ""} {
		id := h.uploadOne(alexKey, fmt.Sprintf("%d.png", i), 20+i, 10)
		files[taken] = id
		if _, err := h.store.DB().Exec("UPDATE files SET visibility='members',show_camera=1 WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.DB().Exec("UPDATE blobs SET taken_at=? WHERE sha256=(SELECT sha256 FROM files WHERE id=?)", taken, id); err != nil {
			t.Fatal(err)
		}
	}
	first, last := files["2024-12-22T00:00:00"], files["2024-12-28T23:59:59"]
	list := h.shared(t, samKey, week)
	if sharedIDs(list) != last+" "+first || list.Items[0].Taken != "2024-12-28T23:59:59" || list.Items[0].At.Year() < 2025 {
		t.Fatalf("%+v", list)
	}
	// The same words in another zone mean the same days.
	if list = h.shared(t, samKey, strings.ReplaceAll(week, "-06:00", "%2B13:00")); sharedIDs(list) != last+" "+first {
		t.Error("the zone moved a camera date", sharedIDs(list))
	}
	if list = h.shared(t, samKey, week+"&limit=1"); sharedIDs(list) != last || !list.More {
		t.Error("limit", sharedIDs(list))
	}
	if list = h.shared(t, samKey, paperWeek); strings.Contains(sharedIDs(list), last) {
		t.Error("a camera date moved a photo into the week it was not added")
	}
	for _, hidden := range []string{"show_camera=0", "visibility='private'", "trashed_at=1", "expires_at=1", "user_id=NULL"} {
		if _, err := h.store.DB().Exec("UPDATE files SET "+hidden+" WHERE id=?", last); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{samKey, alexKey} {
			if list := h.shared(t, key, week); sharedIDs(list) != first {
				t.Errorf("%s: %s", hidden, sharedIDs(list))
			}
		}
		if _, err := h.store.DB().Exec("UPDATE files SET show_camera=1,visibility='members',trashed_at=NULL,expires_at=NULL,user_id=? WHERE id=?", alex.ID, last); err != nil {
			t.Fatal(err)
		}
	}
}
