// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/comfylib/navigation"

	"imvault/internal/models"
	"imvault/internal/store"
)

type galleryGroup struct {
	Title string
	Grid  fileCardsView
}

func groupGallery(grid fileCardsView, dates libraryDates) []galleryGroup {
	if dates.Sort != "taken" {
		return nil
	}
	var groups []galleryGroup
	for _, file := range grid.Files {
		title := "Unknown date taken"
		if taken, err := time.Parse("2006-01-02T15:04:05", file.TakenAt); err == nil {
			title = taken.Format("January 2006")
		}
		if len(groups) == 0 || groups[len(groups)-1].Title != title {
			group := galleryGroup{Title: title, Grid: grid}
			group.Grid.Files = nil
			group.Grid.ShowTaken = false
			groups = append(groups, group)
		}
		group := &groups[len(groups)-1]
		group.Grid.Files = append(group.Grid.Files, file)
	}
	return groups
}

type galleryNavigation struct {
	Back      string
	BackLabel string
	Previous  string
	Next      string
}

func galleryQuery(search string, dates libraryDates, photos photoFilters, page int, detail bool) url.Values {
	query := url.Values{}
	photos.set(query)
	for key, value := range map[string]string{"q": search, "sort": dates.Sort, "year": dates.Year, "month": dates.Month} {
		if value != "" {
			query.Set(key, value)
		}
	}
	if page > 1 {
		query.Set("page", strconv.Itoa(page))
	}
	if detail {
		query.Set("from", "gallery")
	}
	return query
}

func (s *Server) galleryNavigation(r *http.Request, user *models.User, file *models.File) galleryNavigation {
	query := r.URL.Query()
	if query.Get("from") != "gallery" || user == nil || file.UserID == nil || *file.UserID != user.ID {
		return galleryNavigation{}
	}
	page := queryInt(r, "page", 1)
	if page < 1 || page > math.MaxInt/defaultPageSize {
		return galleryNavigation{}
	}
	filter := store.FileQuery{OwnerID: &user.ID}
	list := photoList{Path: galleryPath, Query: query.Get("q")}
	var err error
	if list.Dates, err = applyLibraryDates(query, &filter); err != nil {
		return galleryNavigation{}
	}
	return s.browse(r, file.ID, list, query, page, filter, "Back to gallery")
}

// listNavigation leads back to the list a photo was opened from, and to the
// photos beside it there.
func (s *Server) listNavigation(r *http.Request, user *models.User, file *models.File, origin *url.URL) galleryNavigation {
	if nav := s.galleryNavigation(r, user, file); nav.Back != "" {
		return nav
	}
	if nav := s.sharedNavigation(r, user, file, origin); nav.Back != "" {
		return nav
	}
	return s.albumNavigation(r, user, file, origin)
}

// sharedNavigation is galleryNavigation for what is shared with a member.
func (s *Server) sharedNavigation(r *http.Request, user *models.User, file *models.File, back *url.URL) galleryNavigation {
	if user == nil || back == nil || back.Path != sharedPath || back.Fragment != "file-"+file.ID {
		return galleryNavigation{}
	}
	query := back.Query()
	page, err := strconv.Atoi(query.Get("page"))
	if err != nil || page < 1 || page > math.MaxInt/defaultPageSize {
		page = 1
	}
	list := photoList{Path: sharedPath, Query: query.Get("q")}
	nav := s.browse(r, file.ID, list, query, page, store.FileQuery{VisibleTo: &user.ID}, "Back to recent photos")
	if nav.Back != "" {
		nav.Back = back.String() // as it was, like the way back to an album
	}
	return nav
}

// browse finds the photos beside one in a list, as searched by query.
func (s *Server) browse(r *http.Request, id string, list photoList, query url.Values, page int, filter store.FileQuery, label string) galleryNavigation {
	filter.Search = list.Query
	var err error
	if list.Photos, err = s.applyPhotoFilters(r.Context(), query, &filter); err != nil {
		s.log.Warn("photo navigation", "error", err)
		return galleryNavigation{}
	}
	nav := galleryNavigation{Back: list.address(page) + "#file-" + id, BackLabel: label}
	nav.Previous, nav.Next = s.photoNeighbors(r, id, page, filter, list.photo)
	return nav
}

func albumFilesForViewer(albumID int64, user *models.User) store.FileQuery {
	filter := store.FileQuery{AlbumID: &albumID}
	if user == nil {
		filter.PublicOnly = true
	} else {
		filter.VisibleTo = &user.ID
	}
	return filter
}

func (s *Server) albumNavigation(r *http.Request, user *models.User, file *models.File, back *url.URL) galleryNavigation {
	if back == nil || back.Fragment != "file-"+file.ID || !albumListPath.MatchString(back.Path) {
		return galleryNavigation{}
	}
	page := 1
	if pages, ok := back.Query()["page"]; ok {
		var err error
		if len(pages) != 1 {
			return galleryNavigation{}
		}
		page, err = strconv.Atoi(pages[0])
		if err != nil || page < 1 || page > math.MaxInt/defaultPageSize {
			return galleryNavigation{}
		}
	}
	album, err := s.store.AlbumBySlugUncounted(r.Context(), strings.TrimPrefix(back.Path, "/a/"))
	if err != nil || !canViewAlbum(user, album) {
		return galleryNavigation{}
	}
	nav := galleryNavigation{Back: back.String(), BackLabel: "Back to album"}
	nav.Previous, nav.Next = s.photoNeighbors(r, file.ID, page, albumFilesForViewer(album.ID, user), func(id string, page int) string {
		target := navigation.Anchor(albumPagePath(back.Path, page), "file-"+id)
		return navigation.Link("/f/"+id, target)
	})
	return nav
}

func (s *Server) photoNeighbors(r *http.Request, id string, page int, filter store.FileQuery, link func(string, int) string) (previous, next string) {
	filter.Offset = max(0, (page-1)*defaultPageSize-1)
	filter.Limit = defaultPageSize + 2
	files, err := s.store.ListFiles(r.Context(), filter)
	if err != nil {
		s.log.Warn("photo navigation", "error", err)
		return "", ""
	}
	neighbor := func(index int) string {
		if index < 0 || index >= len(files) {
			return ""
		}
		return link(files[index].ID, (filter.Offset+index)/defaultPageSize+1)
	}
	for index, match := range files {
		if match.ID == id {
			return neighbor(index - 1), neighbor(index + 1)
		}
	}
	return "", ""
}
