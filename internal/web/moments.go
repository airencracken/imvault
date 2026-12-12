// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"imvault/internal/store"
)

type momentsView struct {
	base
	Options    store.MomentOptions
	Groups     []store.Moment
	Years      []string
	Next, Prev string
	Fallback   bool
}

func momentPage(raw string) (int, bool) {
	page, err := strconv.Atoi(raw)
	return page, err == nil && page >= 1 && page <= 1000000 && strconv.Itoa(page) == raw
}

func momentFilters(r *http.Request) (store.MomentOptions, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	o := store.MomentOptions{Mode: q.Get("mode"), Year: q.Get("year"), Page: 1, Unfiled: q.Has("unfiled")}
	if err != nil {
		return o, false
	}
	for k, values := range q {
		if len(values) != 1 || !slices.Contains([]string{"mode", "page", "year", "unfiled"}, k) {
			return o, false
		}
	}
	if q.Has("page") {
		page, valid := momentPage(q.Get("page"))
		if !valid {
			return o, false
		}
		o.Page = page
	}
	if o.Mode == "" {
		o.Mode = "outing"
	}
	if !slices.Contains([]string{"outing", "day", "trip", "uploads"}, o.Mode) || o.Year != "" && !validLibraryNumber(o.Year, 4, 9999) || o.Unfiled && q.Get("unfiled") != "1" {
		return o, false
	}
	if o.Mode == "uploads" {
		o.Year = ""
	}
	o.Zone, err = time.LoadLocation(preferredTimezone(r))
	if err != nil {
		o.Zone = time.UTC
	}
	return o, true
}

func (s *Server) showMoments(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	o, ok := momentFilters(r)
	if !ok {
		s.fail(w, r, 400, "Choose a valid grouping, year and page.")
		return
	}
	owner := currentUser(r.Context()).ID
	v := momentsView{base: s.base(r, "Moments"), Options: o}
	years, err := s.store.CaptureYears(r.Context(), owner)
	if err != nil {
		s.fail(w, r, 500, "Could not load camera dates.")
		return
	}
	v.Years = years
	groups, more, err := s.store.Moments(r.Context(), owner, o)
	q := r.URL.Query()
	if err == nil && len(groups) == 0 && !q.Has("mode") && o.Year == "" && o.Page == 1 {
		o.Mode = "uploads"
		v.Fallback = true
		v.Options = o
		groups, more, err = s.store.Moments(r.Context(), owner, o)
	}
	if err != nil {
		s.fail(w, r, 500, "Could not load moments.")
		return
	}
	v.Groups = groups
	q.Set("mode", o.Mode)
	link := func(page int) string { q.Set("page", strconv.Itoa(page)); return "/moments?" + q.Encode() }
	if o.Page > 1 {
		v.Prev = link(o.Page - 1)
	}
	if more {
		v.Next = link(o.Page + 1)
	}
	s.renderPage(w, r, 200, "moments", v)
}

func (s *Server) keepMoment(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	if r.ParseForm() != nil || len(r.PostForm["title"]) != 1 {
		s.fail(w, r, 400, "Give the album a title.")
		return
	}
	album, _, err := s.store.NewPrivateAlbum(r.Context(), currentUser(r.Context()).ID, r.PostForm["files"], r.PostForm.Get("title"))
	if err != nil {
		code, message := libraryError(err)
		s.fail(w, r, code, message)
		return
	}
	http.Redirect(w, r, "/a/"+album.Slug, http.StatusSeeOther)
}

type momentPreview struct {
	Title string   `json:"title"`
	Count int      `json:"count"`
	Picks []string `json:"picks"`
}

type momentResponse struct {
	Mode    string          `json:"mode"`
	Page    int             `json:"page"`
	More    bool            `json:"more"`
	Moments []momentPreview `json:"moments"`
}

func (s *Server) apiMoments(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	o, ok := momentFilters(r)
	if !ok {
		writeAPIError(w, 400, "invalid moment filters")
		return
	}
	groups, more, err := s.store.Moments(r.Context(), currentUser(r.Context()).ID, o)
	if err != nil {
		writeAPIError(w, 500, "could not load moments")
		return
	}
	result := momentResponse{o.Mode, o.Page, more, []momentPreview{}}
	for _, m := range groups {
		item := momentPreview{Title: m.Title, Count: len(m.Photos)}
		for _, p := range m.Highlights {
			item.Picks = append(item.Picks, p.ID)
		}
		result.Moments = append(result.Moments, item)
	}
	writeJSON(w, 200, result)
}
