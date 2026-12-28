// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
)

const (
	sharedMax = 20
	// sharedSpan leaves room for a week in which the clocks change.
	sharedSpan = 8 * 24 * time.Hour
)

// apiSharedItemJSON is one photo or clip in GET /api/v1/shared. Comfyware apps
// that serve this route share its shape, except that Imvault's IDs are text.
type apiSharedItemJSON struct {
	// Kind is "photo" or "clip", at /f/ID.
	Kind string `json:"kind"`
	ID   string `json:"id"`
	From string `json:"from"`
	// Text is the description. File names are left out: they say nothing.
	Text string `json:"text"`
	// Group is the newest shared album the file is in, at /a/ALBUM_ID.
	Group    string    `json:"group,omitempty"`
	Album    string    `json:"album_id,omitempty"`
	Width    int       `json:"width"`
	Height   int       `json:"height"`
	ThumbURL string    `json:"thumb_url,omitempty"`
	At       time.Time `json:"at"`
	// Taken is the camera's own wall time, only when the caller asked by it.
	Taken string `json:"taken_at,omitempty"`
}

type apiSharedJSON struct {
	Items []apiSharedItemJSON `json:"items"`
	More  bool                `json:"more"`
}

// sharedWindow reads which stretch of time to look at. The caller names both ends,
// so what a week is stays its business. With by=taken it means when photos were
// taken, not when they were uploaded.
func sharedWindow(raw string) (from, until time.Time, limit int, taken, ok bool) {
	values, err := url.ParseQuery(raw)
	if err != nil || len(values["from"]) != 1 || len(values["until"]) != 1 ||
		values.Has("by") && !slices.Equal(values["by"], []string{"taken"}) {
		return from, until, 0, false, false
	}
	from, fromErr := time.Parse(time.RFC3339, values.Get("from"))
	until, untilErr := time.Parse(time.RFC3339, values.Get("until"))
	limit, limited := sharedLimit(values["limit"])
	taken = values.Has("by")
	for _, known := range []string{"by", "from", "until", "limit"} {
		values.Del(known)
	}
	ok = limited && errors.Join(fromErr, untilErr) == nil && len(values) == 0 && from.Year() >= 2000 && until.Year() < 10000 &&
		until.After(from) && until.Sub(from) <= sharedSpan
	return from, until, limit, taken, ok
}

func sharedLimit(given []string) (int, bool) {
	if len(given) == 0 {
		return sharedMax, true
	}
	limit, err := strconv.Atoi(given[0])
	return limit, err == nil && len(given) == 1 && limit >= 1 && limit <= sharedMax && strconv.Itoa(limit) == given[0]
}

// apiShared lists what members added and shared with everyone in a stretch of
// time, for Overlook's Sunday paper.
func (s *Server) apiShared(w http.ResponseWriter, r *http.Request) {
	from, until, limit, taken, ok := sharedWindow(r.URL.RawQuery)
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "give from and until as times such as 2026-12-20T08:00:00Z, at most 8 days apart, and optionally a limit from 1 to 20 and by=taken")
		return
	}
	noStore(w)
	if !approvedTerms(w, r) {
		return
	}
	list := s.store.SharedBetween
	if taken {
		list = s.store.SharedTaken
	}
	files, err := list(r.Context(), from, until, limit+1)
	if err != nil {
		s.log.Error("api: list shared files", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "database error")
		return
	}
	out := apiSharedJSON{Items: []apiSharedItemJSON{}, More: len(files) > limit}
	for _, f := range files[:min(limit, len(files))] {
		item := apiSharedItemJSON{Kind: "photo", ID: f.ID, From: f.Username, Text: searchText(f.Description, apiSearchText),
			Group: searchText(f.Album, apiSearchText), Album: f.AlbumSlug, Width: f.Width, Height: f.Height, At: f.CreatedAt.UTC()}
		if taken {
			item.Taken = f.TakenAt
		}
		if f.IsVideo() {
			item.Kind = "clip"
		}
		if f.Rotation%180 != 0 {
			item.Width, item.Height = item.Height, item.Width
		}
		if f.ThumbKey != "" {
			item.ThumbURL = s.absoluteURL(r, f.ThumbURL())
		}
		out.Items = append(out.Items, item)
	}
	writeJSON(w, http.StatusOK, out)
}
