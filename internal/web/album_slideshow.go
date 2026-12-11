// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"imvault/internal/models"
	"imvault/internal/store"
)

// slideshowIntervals are the seconds a slide may stay up while playing.
var slideshowIntervals = []int{3, 5, 10, 20}

// defaultSlideshowInterval is used until the viewer picks another.
const defaultSlideshowInterval = 5

// slide is one file as the slideshow shows it.
type slide struct {
	Src, Poster, Original, Mime, Label string
	IsVideo                            bool
}

// slideshowState is what the address says: which slide, how fast, and
// whether it is playing.
type slideshowState struct {
	Position, Interval int
	Playing            bool
}

type slideshowView struct {
	base
	Album *models.Album
	Slide *slide
	State slideshowState
	Total int
	// Prev, Next, Play and Pause are the addresses of the controls, so the
	// slideshow works as plain links without JavaScript.
	Prev, Next, Play, Pause, Exit, Action string
	// Advance is where a playing slideshow goes next, written into a
	// refresh that only applies without JavaScript.
	Advance string
	// NextImage is fetched ahead so the next slide appears at once.
	NextImage string
	Intervals []int
}

// readSlideshowState reads the address, putting anything out of range back
// in it rather than refusing: a slideshow link that has gone stale because
// files were removed still opens.
func readSlideshowState(q url.Values, total int) slideshowState {
	state := slideshowState{Position: 1, Interval: defaultSlideshowInterval, Playing: q.Get("play") == "1"}
	if n, err := strconv.Atoi(q.Get("n")); err == nil && n >= 1 {
		state.Position = min(n, max(total, 1))
	}
	if every, err := strconv.Atoi(q.Get("every")); err == nil && slices.Contains(slideshowIntervals, every) {
		state.Interval = every
	}
	return state
}

// slideshowURL is the address of a slideshow state.
func slideshowURL(base string, state slideshowState) string {
	q := url.Values{"n": {strconv.Itoa(state.Position)}, "every": {strconv.Itoa(state.Interval)}}
	if state.Playing {
		q.Set("play", "1")
	}
	return base + "?" + q.Encode()
}

// step moves through the slideshow, wrapping round at either end.
func (st slideshowState) step(by, total int) slideshowState {
	if total < 1 {
		return st
	}
	st.Position = ((st.Position-1+by)%total+total)%total + 1
	return st
}

// handleAlbumSlideshow plays an album to anyone who may see its page, showing
// the same files the page lists for them.
func (s *Server) handleAlbumSlideshow(w http.ResponseWriter, r *http.Request) {
	album, err := s.store.AlbumBySlugUncounted(r.Context(), r.PathValue("slug"))
	user := currentUser(r.Context())
	if errors.Is(err, store.ErrNotFound) || (err == nil && !canViewAlbum(user, album)) {
		s.notFound(w, r, "No album by that name.")
		return
	}
	if err != nil {
		s.log.Error("slideshow: lookup", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	if user != nil {
		noStore(w)
	}
	base := "/a/" + album.Slug
	s.renderSlideshow(w, r, album, albumFilesForViewer(album.ID, user), base, base+"/slideshow", func(f *models.File) slide {
		return slide{Src: f.PreviewURL(), Poster: f.ThumbURL(), Original: "/f/" + f.ID + "/raw", Mime: f.Mime,
			Label: slideLabel(f, f.OriginalName), IsVideo: f.IsVideo()}
	})
}

// handleSharedSlideshow plays a share link's album to its guests, through the
// link's own routes, so every image is the copy without metadata.
func (s *Server) handleSharedSlideshow(w http.ResponseWriter, r *http.Request) {
	link, album, r, ok := s.resolveShareLink(w, r)
	if !ok {
		return
	}
	// Every address is relative to /s/<code>/slideshow, so the page never
	// repeats the token: "./" is the album page.
	s.renderSlideshow(w, r, album, sharedFiles(link), "./", "slideshow", func(f *models.File) slide {
		return slide{Src: guestURL(f.PreviewURL()), Poster: guestURL(f.ThumbURL()),
			Original: "f/" + f.ID + "/raw", Mime: f.Mime, Label: slideLabel(f, ""), IsVideo: f.IsVideo()}
	})
}

// slideLabel is a slide's text alternative: its description, else the name
// given, else what kind of file it is.
func slideLabel(f *models.File, name string) string {
	switch {
	case f.Description != "":
		return f.Description
	case name != "":
		return name
	case f.IsVideo():
		return "Clip"
	}
	return "Photo"
}

// renderSlideshow reads the slide the address asks for, and the one after it
// to fetch ahead, and renders the page.
func (s *Server) renderSlideshow(w http.ResponseWriter, r *http.Request, album *models.Album, filter store.FileQuery, exit, action string, toSlide func(*models.File) slide) {
	total, err := s.store.CountFiles(r.Context(), filter)
	if err != nil {
		s.log.Error("slideshow: count", "album", album.ID, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	state := readSlideshowState(r.URL.Query(), total)
	view := slideshowView{
		base: s.base(r, album.Title+" slideshow"), Album: album, State: state, Total: total,
		Exit: exit, Action: action, Intervals: slideshowIntervals,
	}
	if total > 0 {
		filter.Limit, filter.Offset = 2, state.Position-1
		files, err := s.store.ListFiles(r.Context(), filter)
		if err != nil {
			s.log.Error("slideshow: list", "album", album.ID, "error", err)
			s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
			return
		}
		if len(files) > 0 {
			current := toSlide(files[0])
			view.Slide = &current
		}
		if len(files) > 1 && !files[1].IsVideo() {
			view.NextImage = toSlide(files[1]).Src
		}
		view.fillControls(action, total)
	}
	if viaShareLink(r.Context()) {
		s.renderGuestPage(w, r, http.StatusOK, guestSlideshowPolicy, "slideshow", view)
		return
	}
	s.renderPage(w, r, http.StatusOK, "slideshow", view)
}

// fillControls writes the addresses each control leads to.
func (v *slideshowView) fillControls(action string, total int) {
	state := v.State
	v.Prev = slideshowURL(action, state.step(-1, total))
	v.Next = slideshowURL(action, state.step(1, total))
	playing, paused := state, state
	playing.Playing, paused.Playing = true, false
	v.Play, v.Pause = slideshowURL(action, playing), slideshowURL(action, paused)
	if state.Playing && total > 1 {
		v.Advance = fmt.Sprintf("%d;url=%s", state.Interval, v.Next)
	}
}
