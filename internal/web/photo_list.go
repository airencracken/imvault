// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"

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

// NamesTo is the address of the same search with the matches by name.
func (l photoList) NamesTo() string {
	l.Photos.Shows = false
	return l.address(1)
}

// FacesTo is the address that turns the face filter on, or off again.
func (l photoList) FacesTo() string {
	l.Photos.Faces = !l.Photos.Faces
	return l.address(1)
}

// Searched reports whether words were searched for.
func (l photoList) Searched() bool { return strings.TrimSpace(l.Query) != "" }

// empty says why the list shows nothing.
func (l photoList) empty() string {
	switch {
	case l.Searched() && (l.Photos.Faces || l.Dates.Year != "" || l.Dates.Month != ""):
		return "Nothing found for “" + l.Query + "” with these filters."
	case l.Searched():
		return "Nothing found for “" + l.Query + "”. Try other words."
	case l.Narrowed():
		return "No photos or clips match these filters."
	case l.Shared():
		return "Nothing has been shared yet."
	}
	return "You have not uploaded anything yet."
}

// listPhotos searches the files that filter selects and returns one page of
// them. The filter alone decides who may see what, so it must say so.
//
// Words are looked for in names and in photos. Matches by name are the list,
// with the best photos above them. When no name matches, the photos are the
// list. An address that asks for photos shows only those.
func (s *Server) listPhotos(r *http.Request, list *photoList, filter store.FileQuery) ([]*models.File, paginationView, error) {
	ctx, p := r.Context(), &list.Photos
	asked := s.photoFilters(ctx, r.URL.Query(), p)
	filter.Search, filter.WithFaces = list.Query, p.Faces
	total, err := s.store.CountFiles(ctx, filter)
	if err != nil {
		return nil, paginationView{}, err
	}
	p.Named = total
	if asked || p.On && list.Searched() && !namesAFile(list.Query) && (total == 0 || queryInt(r, "page", 1) <= 1) {
		if filter, err = s.findInPhotos(ctx, p, filter, asked); err != nil {
			return nil, paginationView{}, err
		}
	}
	if p.Shows {
		if total, err = s.store.CountFiles(ctx, filter); err != nil {
			return nil, paginationView{}, err
		}
	}
	page, pg := pagination(r, total)
	filter.Limit = defaultPageSize
	filter.Offset = (page - 1) * defaultPageSize
	files, err := s.store.ListFiles(ctx, filter)
	if err != nil {
		return nil, paginationView{}, err
	}
	p.Total = total
	s.describePhotos(ctx, p, filter, list.Searched())
	return files, pg, nil
}

// findInPhotos looks for the words in photos. It returns the filter for the
// list: what was found, or the matches by name with the best photos above.
func (s *Server) findInPhotos(ctx context.Context, p *photoFilters, named store.FileQuery, asked bool) (store.FileQuery, error) {
	inPhotos := named
	switch err := s.searchPhotos(ctx, p, &inPhotos); {
	case err != nil && asked:
		return named, err
	case err != nil: // the search by name still works
		s.log.Error("search in photos", "error", err)
	case asked || p.Named == 0 && len(inPhotos.Looks) > 0:
		p.Shows = true
		return inPhotos, nil
	case len(inPhotos.Looks) > 0:
		s.hintPhotos(ctx, p, inPhotos)
	}
	return named, nil
}

// fileName matches words nobody would use for what a photo shows: they are
// from the name of a file, or its ID.
var fileName = regexp.MustCompile(`(?i)_|\.(jpe?g|png|gif|webp|heic|avif|mp4|webm|mov)$|\d\p{L}|\p{L}\d`)

// namesAFile reports whether a search is for a file by its name or ID. In
// photos it would only find what is a little like nonsense.
func namesAFile(text string) bool {
	return slices.ContainsFunc(strings.Fields(text), func(word string) bool {
		return len(word) >= 5 && fileName.MatchString(word)
	})
}
