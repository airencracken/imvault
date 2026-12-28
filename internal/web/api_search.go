// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/airencracken/comfylib/plaintext"

	"imvault/internal/apikeys"
	"imvault/internal/models"
	"imvault/internal/store"
)

const (
	apiSearchLength  = 200
	apiSearchDefault = 10
	apiSearchMax     = 20
	apiSearchText    = 280
)

// apiSearchItemJSON has the shape every Comfyware app answers GET
// /api/v1/search with, except that Imvault's IDs are text.
type apiSearchItemJSON struct {
	// Kind is "album", "photo" or "clip".
	Kind string `json:"kind"`
	// ID is a file's ID or an album's slug: /f/ID or /a/ID.
	ID    string    `json:"id"`
	From  string    `json:"from"`
	Text  string    `json:"text"`
	About string    `json:"about"`
	At    time.Time `json:"at"`
	// Taken is the day the camera recorded, for a file that has one.
	Taken string `json:"taken,omitempty"`
	// Files counts what the key's owner can see in an album.
	Files    *int   `json:"files,omitempty"`
	ThumbURL string `json:"thumb_url,omitempty"`
}

type apiSearchJSON struct {
	Items []apiSearchItemJSON `json:"items"`
	More  bool                `json:"more"`
}

func apiSearchParameters(raw string) (query string, limit int, ok bool) {
	values, err := url.ParseQuery(raw)
	if err != nil || len(values["q"]) != 1 {
		return "", 0, false
	}
	query, limit = strings.TrimSpace(values.Get("q")), apiSearchDefault
	if query == "" || !utf8.ValidString(query) || utf8.RuneCountInString(query) > apiSearchLength || strings.ContainsFunc(query, unicode.IsControl) {
		return "", 0, false
	}
	if given := values["limit"]; len(given) > 0 {
		limit, err = strconv.Atoi(given[0])
		if err != nil || len(given) != 1 || limit < 1 || limit > apiSearchMax || strconv.Itoa(limit) != given[0] {
			return "", 0, false
		}
	}
	values.Del("q")
	values.Del("limit")
	return query, limit, len(values) == 0
}

// apiSearch finds the key owner's own files, as their gallery search does,
// and the albums on their albums page, their own and other people's, by title
// or description. What was asked is never logged.
func (s *Server) apiSearch(w http.ResponseWriter, r *http.Request) {
	query, limit, ok := apiSearchParameters(r.URL.RawQuery)
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "q must be 1 to 200 characters, sent once, with nothing else but a limit from 1 to 20")
		return
	}
	noStore(w)
	if !approvedTerms(w, r) {
		return
	}
	user := currentUser(r.Context())
	albums, err := s.matchingAlbums(r.Context(), user.ID, query)
	if err != nil {
		s.log.Error("api: search albums", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "database error")
		return
	}
	files, err := s.store.ListFiles(r.Context(), store.FileQuery{OwnerID: &user.ID, Search: query, Limit: limit + 1})
	if err != nil {
		s.log.Error("api: search files", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "database error")
		return
	}
	out := apiSearchJSON{Items: []apiSearchItemJSON{}, More: len(albums)+len(files) > limit}
	// Albums come first, but leave half the room for files.
	albums = albums[:min(len(albums), max((limit+1)/2, limit-len(files)))]
	files = files[:min(len(files), limit-len(albums))]
	ids := make([]int64, len(albums))
	for i, album := range albums {
		ids[i] = album.ID
	}
	covers, err := s.store.AlbumCollages(r.Context(), user.ID, ids)
	if err != nil {
		s.log.Error("api: search covers", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "database error")
		return
	}
	for _, album := range albums {
		item := apiSearchItemJSON{Kind: "album", ID: album.Slug, From: album.Username, Text: searchText(album.Description, apiSearchText),
			About: searchText(album.Title, apiSearchText), At: album.CreatedAt.UTC(), Files: &album.FileCount}
		if tiles := covers[album.ID]; len(tiles) > 0 {
			item.ThumbURL = s.absoluteURL(r, tiles[0])
		}
		out.Items = append(out.Items, item)
	}
	for _, f := range files {
		item := apiSearchItemJSON{Kind: "photo", ID: f.ID, From: user.Username, Text: searchText(f.Description, apiSearchText),
			About: searchText(f.OriginalName, apiSearchText), At: f.CreatedAt.UTC()}
		if f.IsVideo() {
			item.Kind = "clip"
		}
		if taken, err := time.Parse(time.DateOnly, f.TakenAt[:min(len(f.TakenAt), len(time.DateOnly))]); err == nil {
			item.Taken = taken.Format(time.DateOnly)
		}
		if f.ThumbKey != "" {
			item.ThumbURL = s.absoluteURL(r, f.ThumbURL())
		}
		out.Items = append(out.Items, item)
	}
	writeJSON(w, http.StatusOK, out)
}

// matchingAlbums filters what the albums page lists: the member's own albums,
// then other people's they can see.
func (s *Server) matchingAlbums(ctx context.Context, user int64, query string) ([]*models.Album, error) {
	own, err := s.store.AlbumsByUserWithVisibleCounts(ctx, user)
	if err != nil {
		return nil, err
	}
	shared, err := s.store.AlbumsVisibleTo(ctx, user)
	if err != nil {
		return nil, err
	}
	query = strings.ToLower(query)
	matches := []*models.Album{}
	for _, album := range append(own, shared...) {
		if strings.Contains(strings.ToLower(album.Title), query) || strings.Contains(strings.ToLower(album.Description), query) {
			matches = append(matches, album)
		}
	}
	return matches, nil
}

// searchText is text as one line of at most limit characters.
func searchText(text string, limit int) string {
	line := plaintext.Line(text, len(text))
	if utf8.RuneCountInString(line) <= limit {
		return line
	}
	return plaintext.Line(line, limit-1) + "…"
}

// approvedTerms refuses a key whose owner approved only their own library.
func approvedTerms(w http.ResponseWriter, r *http.Request) bool {
	if apiKeyTerms(r.Context()) >= apikeys.Terms {
		return true
	}
	writeJSON(w, http.StatusForbidden, map[string]string{
		"error":   "approval_needed",
		"message": "This key was made when keys could read only your own photos and albums. Connect again, or create a new key, to allow searching and what other people share.",
	})
	return false
}
