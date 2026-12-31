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
	filter := store.FileQuery{OwnerID: &user.ID, Search: query.Get("q")}
	dates, err := applyLibraryDates(query, &filter)
	if err != nil {
		return galleryNavigation{}
	}
	search := filter.Search
	photos, err := s.applyPhotoFilters(r, &filter)
	if err != nil {
		s.log.Warn("photo navigation", "error", err)
		return galleryNavigation{}
	}
	back := galleryQuery(search, dates, photos, page, false).Encode()
	nav := galleryNavigation{Back: "/gallery?" + back + "#file-" + file.ID, BackLabel: "Back to gallery"}
	nav.Previous, nav.Next = s.photoNeighbors(r, file.ID, page, filter, func(id string, page int) string {
		return "/f/" + id + "?" + galleryQuery(search, dates, photos, page, true).Encode()
	})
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
