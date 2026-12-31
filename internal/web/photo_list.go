// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"

	"github.com/airencracken/comfylib/navigation"

	"imvault/internal/models"
	"imvault/internal/store"
)

const (
	galleryPath = "/gallery"
	sharedPath  = "/recent"
)

// photoList is a list of photos a member can search: their own gallery, or
// what is shared with them. It holds what was asked for, and it can address
// its own pages and the photos in it so that both keep the search.
type photoList struct {
	Path   string // galleryPath or sharedPath
	Query  string
	Dates  libraryDates // the gallery only
	Photos photoFilters
	// Any says that the list has photos on this page.
	Any bool
}

// Shared reports whether the list reaches beyond the member's own photos.
func (l photoList) Shared() bool { return l.Path == sharedPath }

// SearchLabel says which photos the search box searches.
func (l photoList) SearchLabel() string {
	if l.Shared() {
		return "Search shared photos"
	}
	return "Search your gallery"
}

// Narrowed reports whether anything was asked for.
func (l photoList) Narrowed() bool {
	return l.Query != "" || l.Dates.Year != "" || l.Dates.Month != "" || l.Photos.Faces
}

func (l photoList) address(page int) string {
	if query := galleryQuery(l.Query, l.Dates, l.Photos, page, false).Encode(); query != "" {
		return l.Path + "?" + query
	}
	return l.Path
}

// photo is the address of a photo's page that leads back to this list.
func (l photoList) photo(id string, page int) string {
	if l.Shared() {
		return navigation.Link("/f/"+id, navigation.Anchor(l.address(page), "file-"+id))
	}
	return "/f/" + id + "?" + galleryQuery(l.Query, l.Dates, l.Photos, page, true).Encode()
}

// inPhotos is the same list searched by what photos show.
func (l photoList) inPhotos() photoList {
	l.Photos = photoFilters{Shows: true, Faces: l.Photos.Faces}
	return l
}

// HintTo is the address of everything the hint is the start of.
func (l photoList) HintTo() string { return l.inPhotos().address(1) }

// HintPhoto is the address of a photo in the hint. It leads back to them all.
func (l photoList) HintPhoto(f *models.File) string { return l.inPhotos().photo(f.ID, 1) }

// empty says why the list shows nothing.
func (l photoList) empty() string {
	switch {
	case l.Photos.Shows:
		return "No photo here looks like that. Try other words."
	case len(l.Photos.Hint) > 0:
		return "Nothing matches by name, description, tag or ID."
	case l.Narrowed():
		return "No photos or clips match these filters."
	case l.Shared():
		return "Nothing has been shared yet."
	}
	return "You have not uploaded anything yet."
}

// listPhotos searches the files that filter selects and returns one page of
// them. The filter alone decides who may see what, so it must say so.
func (s *Server) listPhotos(r *http.Request, list *photoList, filter store.FileQuery) ([]*models.File, paginationView, error) {
	ctx := r.Context()
	filter.Search = list.Query
	var err error
	if list.Photos, err = s.applyPhotoFilters(ctx, r.URL.Query(), &filter); err != nil {
		return nil, paginationView{}, err
	}
	total, err := s.store.CountFiles(ctx, filter)
	if err != nil {
		return nil, paginationView{}, err
	}
	page, pg := pagination(r, total)
	filter.Limit = defaultPageSize
	filter.Offset = (page - 1) * defaultPageSize
	files, err := s.store.ListFiles(ctx, filter)
	if err != nil {
		return nil, paginationView{}, err
	}
	list.Any = len(files) > 0
	s.hintPhotos(ctx, &list.Photos, filter)
	return files, pg, nil
}
