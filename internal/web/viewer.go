// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"

	"imvault/internal/models"
)

// viewerItem is one file as the full-screen viewer reads it from a tile. The
// viewer has no list of its own: it opens what a page already shows and reads
// further pages of that same listing, so it can never reach a file the
// listing would not have shown.
type viewerItem struct {
	ID, Kind, Label string
	// Src fills the screen and Thumb stands in while it loads.
	Src, Thumb string
	// Clip is what a video plays.
	Clip string
	// Full has more detail than Src, for zooming in. It is blank when there
	// is nothing better, or nothing a browser can show the right way up.
	Full string
	// Width and Height are the photo's own size as it is shown.
	Width, Height int
	// Page is the photo's own page; a share link's guest has a Download
	// address instead.
	Page, Download string
}

// The kinds of file the viewer tells apart.
const (
	viewerPhoto     = "photo"
	viewerAnimation = "animation"
	viewerClip      = "clip"
)

// zoomable are the original formats every browser can show.
var zoomable = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true}

func newViewerItem(f *models.File, page string) viewerItem {
	item := viewerItem{ID: f.ID, Kind: viewerPhoto, Label: slideLabel(f, f.OriginalName),
		Src: f.PreviewURL(), Thumb: f.ThumbURL(), Width: f.Width, Height: f.Height, Page: page}
	if f.Rotation == 90 || f.Rotation == 270 {
		item.Width, item.Height = f.Height, f.Width
	}
	original := "/f/" + f.ID + "/raw"
	switch {
	case f.IsVideo():
		item.Kind, item.Clip = viewerClip, original
	case f.IsAnimated():
		item.Kind = viewerAnimation
	case f.Rotation == 0 && f.PreviewKey != "" && zoomable[f.Mime]:
		// A rotated photo's original is still the way it was uploaded.
		item.Full = original
	}
	return item
}

// newGuestViewerItem is a file as a share link's guest gets it: through the
// link's own routes, which serve every file without its metadata, with no
// name or page of its own.
func newGuestViewerItem(f *models.File, label string) viewerItem {
	item := newViewerItem(f, "")
	item.Label = label
	item.Download = "f/" + f.ID + "/raw"
	for _, address := range []*string{&item.Src, &item.Thumb, &item.Clip, &item.Full} {
		*address = guestURL(*address)
	}
	return item
}

// First is the position of the page's first file in the whole listing.
func (p paginationView) First() int { return (p.Page-1)*defaultPageSize + 1 }

// handleSharedViewer is the share link's album page with the full-screen
// viewer. The album page itself runs no script, so its tiles lead here; "open"
// names the tile to open, and is ignored unless this page shows it.
func (s *Server) handleSharedViewer(w http.ResponseWriter, r *http.Request) {
	s.showSharedAlbum(w, r, true)
}

// withoutOpen takes "open" off a request, so it is not carried into the
// pager's addresses, and returns it.
func withoutOpen(r *http.Request) (*http.Request, string) {
	query := r.URL.Query()
	open := query.Get("open")
	query.Del("open")
	address := url.URL{Path: r.URL.Path, RawQuery: query.Encode()}
	r = r.WithContext(r.Context())
	r.URL = &address
	return r, open
}
