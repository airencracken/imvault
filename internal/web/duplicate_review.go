// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"strconv"

	"imvault/internal/store"
)

type duplicateReviewView struct {
	base
	Groups     []store.DuplicateGroup
	Count      int
	Detail     bool
	Grid       fileCardsView
	Pagination paginationView
	// The start of the other two lists, on the first page.
	Lookalikes, Blurry photoLooksView
	Waiting            bool
}

func (s *Server) handleDuplicateReview(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	owner := currentUser(r.Context()).ID
	id := r.PathValue("id")
	view := duplicateReviewView{base: s.base(r, "Duplicate uploads"), Detail: id != ""}
	var err error
	if view.Detail {
		view.Count, err = s.store.CountDuplicateCopies(r.Context(), owner, id)
	} else {
		view.Count, err = s.store.CountDuplicateGroups(r.Context(), owner)
	}
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Duplicate uploads couldn't be loaded.")
		return
	}
	if view.Detail && view.Count < 2 {
		s.notFound(w, r, "This set of copies is no longer available.")
		return
	}
	page, pager := pagination(r, view.Count)
	view.Pagination = pager
	offset := (page - 1) * defaultPageSize
	if view.Detail {
		files, loadErr := s.store.DuplicateCopies(r.Context(), owner, id, defaultPageSize, offset)
		err = loadErr
		view.Grid = s.grid(r, files, false, false, "", "No copies on this page.")
		view.Grid.ReadingList = "/duplicates/" + id
		if page > 1 {
			view.Grid.ReadingList += "?page=" + strconv.Itoa(page)
		}
	} else {
		view.Groups, err = s.store.DuplicateGroups(r.Context(), owner, defaultPageSize, offset)
		if err == nil && page == 1 {
			err = s.addPhotoLooks(r.Context(), owner, &view)
		}
	}
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Duplicate uploads couldn't be loaded.")
		return
	}
	s.renderPage(w, r, http.StatusOK, "duplicates", view)
}
