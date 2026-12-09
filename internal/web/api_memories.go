// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"

	"github.com/airencracken/comfylib/ui"
)

// apiMemoryJSON is one photo in GET /api/v1/on-this-day.
type apiMemoryJSON struct {
	ID string `json:"id"`
	// TakenAt is the capture time as the camera recorded it: wall time with no
	// zone, the same value the gallery groups by.
	TakenAt  string `json:"taken_at"`
	YearsAgo int    `json:"years_ago"`
	// ThumbURL is the re-encoded thumbnail, which carries no camera details or
	// location. It can be fetched with the same key while it holds read.
	ThumbURL string `json:"thumb_url"`
}

// apiOnThisDayJSON is the body of GET /api/v1/on-this-day.
type apiOnThisDayJSON struct {
	Enabled bool `json:"enabled"`
	// Date is the key owner's calendar date in their display timezone.
	Date  string          `json:"date"`
	Items []apiMemoryJSON `json:"items"`
}

// apiOnThisDay returns the key owner's own photos taken on today's month and
// day in earlier years, exactly as the top of their gallery shows them. When
// the owner has turned "On this day" off, it says so and lists nothing.
func (s *Server) apiOnThisDay(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())
	memories, err := s.memories(r, user)
	if err != nil {
		s.log.Error("api: on this day", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "database error")
		return
	}
	out := apiOnThisDayJSON{Enabled: memories.Enabled, Date: memories.Today.Format("2006-01-02"), Items: []apiMemoryJSON{}}
	for _, group := range groupOnThisDay(memories.Files, memories.Today.Year()) {
		for _, f := range group.Files {
			out.Items = append(out.Items, apiMemoryJSON{
				ID:       f.ID,
				TakenAt:  f.TakenAt,
				YearsAgo: group.YearsAgo,
				ThumbURL: s.absoluteURL(r, f.ThumbURL()),
			})
		}
	}
	noStore(w)
	writeJSON(w, http.StatusOK, out)
}

// apiCollageTileJSON is one cover thumbnail in GET /api/v1/albums/{ref}/collage.
type apiCollageTileJSON struct {
	ThumbURL string `json:"thumb_url"`
}

// apiAlbumCollageJSON is the body of GET /api/v1/albums/{ref}/collage.
type apiAlbumCollageJSON struct {
	Title string `json:"title"`
	Slug  string `json:"slug"`
	// FileCount is what the owner can see in the album now; More is how many
	// of those the cover leaves out, for a "+N" badge.
	FileCount int                  `json:"file_count"`
	More      int                  `json:"more"`
	Tiles     []apiCollageTileJSON `json:"tiles"`
}

// apiAlbumCollage returns the cover of one of the key owner's own albums: up
// to four thumbnails, the pinned cover first, the same ones the albums page
// draws. Albums the key owner does not own, even ones an administrator could
// manage, are reported as missing.
func (s *Server) apiAlbumCollage(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	user := currentUser(r.Context())
	album, err := s.albumByRef(r.Context(), r.PathValue("ref"))
	if err == nil {
		// Scoped to the owner in SQL: anybody else's album is missing.
		album, err = s.store.OwnAlbumWithVisibleCount(r.Context(), user.ID, album.ID)
	}
	if err != nil {
		s.writeAlbumLookupError(w, err)
		return
	}
	previews, err := s.store.AlbumCollages(r.Context(), user.ID, []int64{album.ID})
	if err != nil {
		s.writeAlbumLookupError(w, err)
		return
	}
	// The same arithmetic the albums page uses, so the badge agrees.
	cover := ui.NewCollage(previews[album.ID], album.FileCount, "")
	out := apiAlbumCollageJSON{Title: album.Title, Slug: album.Slug, FileCount: album.FileCount, More: cover.More, Tiles: []apiCollageTileJSON{}}
	for _, url := range cover.Tiles {
		out.Tiles = append(out.Tiles, apiCollageTileJSON{ThumbURL: s.absoluteURL(r, url)})
	}
	writeJSON(w, http.StatusOK, out)
}
