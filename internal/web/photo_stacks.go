// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"math/bits"
	"net/http"
	"strconv"
	"time"

	"imvault/internal/models"
	"imvault/internal/store"
)

const stackReviewLimit = 96

type similarPhoto struct {
	file *models.File
	hash store.PhotoFingerprint
}

type photoStacksView struct {
	base
	Stacks                 []store.PhotoStack
	Stack                  *store.PhotoStack
	Suggestions            [][]*models.File
	Review, Incomplete     bool
	NewerBatch, OlderBatch int
}

func photoFingerprint(raw []byte) (store.PhotoFingerprint, error) {
	reader := bytes.NewReader(raw)
	size, _, err := image.DecodeConfig(reader)
	if err != nil || size.Width < 9 || size.Height < 8 || size.Width > 1200 || size.Height > 1200 {
		return store.PhotoFingerprint{}, errors.New("invalid thumbnail")
	}
	reader.Reset(raw)
	img, _, err := image.Decode(reader)
	if err != nil {
		return store.PhotoFingerprint{}, err
	}
	bounds := img.Bounds()
	plain, color := differenceHash(img, bounds)
	center, _ := differenceHash(img, bounds.Inset(min(bounds.Dx(), bounds.Dy())/8))
	return store.PhotoFingerprint{Difference: plain, Center: center, Color: color}, nil
}

func differenceHash(img image.Image, bounds image.Rectangle) (uint64, int) {
	var lum [9][9]uint32
	var sumR, sumG, sumB uint32
	for y := range 9 {
		for x := range 9 {
			r, g, b, _ := img.At(bounds.Min.X+(2*x+1)*bounds.Dx()/18, bounds.Min.Y+(2*y+1)*bounds.Dy()/18).RGBA()
			lum[y][x] = 3*r + 6*g + b
			sumR, sumG, sumB = sumR+(r>>8), sumG+(g>>8), sumB+(b>>8)
		}
	}
	var difference uint64
	for y := range 8 {
		for x := range 8 {
			difference <<= 1
			switch {
			case (x+y)%2 == 0 && lum[y][x] < lum[y][x+1]:
				difference |= 1
			case (x+y)%2 != 0 && lum[y][x] < lum[y+1][x]:
				difference |= 1
			}
		}
	}
	color := (sumR/81)<<16 | (sumG/81)<<8 | sumB/81
	return difference, int(color)
}

func similarPhotos(a, b similarPhoto) bool {
	if a.file.SHA256 == b.file.SHA256 || a.file.Width < 1 || a.file.Height < 1 || b.file.Width < 1 || b.file.Height < 1 {
		return false
	}
	ratio := float64(a.file.Width) / float64(a.file.Height) / (float64(b.file.Width) / float64(b.file.Height))
	if ratio < 0.8 || ratio > 1.25 {
		return false
	}
	distance := 0
	for _, shift := range []uint{0, 8, 16} {
		x, y := (a.hash.Color>>shift)&255, (b.hash.Color>>shift)&255
		distance += max(x-y, y-x)
	}
	if distance > 58 {
		return false
	}
	return bits.OnesCount64(a.hash.Difference^b.hash.Difference) <= 7 ||
		min(bits.OnesCount64(a.hash.Center^b.hash.Difference), bits.OnesCount64(a.hash.Difference^b.hash.Center)) <= 5
}

func suggestStacks(photos []similarPhoto) [][]*models.File {
	var groups [][]*models.File
	claimed := make(map[string]bool)
	for i, anchor := range photos {
		if claimed[anchor.file.ID] {
			continue
		}
		group := []*models.File{anchor.file}
		for _, candidate := range photos[i+1:] {
			if !claimed[candidate.file.ID] && similarPhotos(anchor, candidate) {
				group = append(group, candidate.file)
				claimed[candidate.file.ID] = true
			}
			if len(group) == 12 {
				break
			}
		}
		if len(group) > 1 {
			groups = append(groups, group)
		}
		if len(groups) == 12 {
			break
		}
	}
	return groups
}

func (s *Server) stackFingerprint(ctx context.Context, file *models.File) (store.PhotoFingerprint, error) {
	hash, ok, err := s.store.PhotoFingerprint(ctx, file.SHA256, file.ThumbKey)
	if err != nil || ok {
		return hash, err
	}
	obj, err := s.objects.Open(ctx, file.ThumbKey)
	if err != nil {
		return hash, err
	}
	defer obj.Close()
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(obj, limit+1))
	if err != nil || len(raw) > limit {
		return hash, errors.New("could not read a thumbnail")
	}
	hash, err = photoFingerprint(raw)
	if err == nil {
		err = s.store.SavePhotoFingerprint(ctx, file.SHA256, file.ThumbKey, hash)
	}
	return hash, err
}

func (s *Server) showPhotoStacks(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	owner := currentUser(r.Context()).ID
	view := photoStacksView{base: s.base(r, "Photo stacks")}
	if raw := r.PathValue("stack"); raw != "" {
		s.showPhotoStack(w, r, owner, raw, view)
		return
	}
	var err error
	view.Stacks, err = s.store.PhotoStacks(r.Context(), owner)
	view.Review = r.URL.Query().Get("review") == "1"
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r, "Photo stack not found.")
		return
	}
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Photo stacks could not be loaded.")
		return
	}
	if view.Review && !s.loadPhotoReview(w, r, owner, &view) {
		return
	}
	s.renderPage(w, r, http.StatusOK, "photo_stacks", view)
}

func (s *Server) showPhotoStack(w http.ResponseWriter, r *http.Request, owner int64, raw string, view photoStacksView) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 {
		s.notFound(w, r, "Photo stack not found.")
		return
	}
	stack, err := s.store.PhotoStack(r.Context(), owner, id)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r, "Photo stack not found.")
		return
	}
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Photo stacks could not be loaded.")
		return
	}
	view.Stack = &stack
	s.renderPage(w, r, http.StatusOK, "photo_stacks", view)
}

func (s *Server) loadPhotoReview(w http.ResponseWriter, r *http.Request, owner int64, view *photoStacksView) bool {
	batch := 1
	if raw := r.URL.Query().Get("batch"); raw != "" {
		var err error
		batch, err = strconv.Atoi(raw)
		if err != nil || batch < 1 || batch > math.MaxInt/stackReviewLimit {
			s.fail(w, r, http.StatusBadRequest, "Invalid photo batch.")
			return false
		}
	}
	release, ok := s.photoReviews.acquire(r.Context())
	if !ok {
		w.Header().Set("Retry-After", "10")
		s.fail(w, r, http.StatusServiceUnavailable, "Photo review is busy. Try again shortly.")
		return false
	}
	defer release()
	files, err := s.store.StackCandidates(r.Context(), owner, stackReviewLimit+1, (batch-1)*stackReviewLimit)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Photo stacks could not be loaded.")
		return false
	}
	if batch > 1 {
		view.NewerBatch = batch - 1
	}
	if len(files) > stackReviewLimit {
		view.OlderBatch = batch + 1
		files = files[:stackReviewLimit]
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var photos []similarPhoto
	for _, file := range files {
		if ctx.Err() != nil {
			view.Incomplete = true
			break
		}
		hash, err := s.stackFingerprint(ctx, file)
		if err != nil {
			view.Incomplete = true
			continue
		}
		photos = append(photos, similarPhoto{file, hash})
	}
	view.Suggestions = suggestStacks(photos)
	return true
}

func (s *Server) changePhotoStack(w http.ResponseWriter, r *http.Request) {
	owner := currentUser(r.Context()).ID
	raw := r.PathValue("stack")
	var id int64
	var err error
	action := r.PostForm.Get("action")
	switch {
	case raw == "" && action == "create":
		id, err = s.store.CreatePhotoStack(r.Context(), owner, r.PostForm["file"], r.PostForm.Get("cover"))
	case raw != "" && (action == "cover" || action == "remove"):
		id, err = strconv.ParseInt(raw, 10, 64)
		if err == nil && id > 0 {
			err = s.store.UpdatePhotoStack(r.Context(), owner, id, action, r.PostForm.Get("cover"))
		} else {
			err = store.ErrNotFound
		}
	default:
		err = store.ErrConflict
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r, "Photo stack or selected photo not found.")
	case errors.Is(err, store.ErrConflict):
		s.fail(w, r, http.StatusBadRequest, "Choose two to twelve owned photos and select a cover from that selection.")
	case err != nil:
		s.fail(w, r, http.StatusInternalServerError, "Could not save the photo stack.")
	case action == "remove":
		http.Redirect(w, r, "/photo-stacks", http.StatusSeeOther)
	default:
		http.Redirect(w, r, fmt.Sprintf("/photo-stacks/%d", id), http.StatusSeeOther)
	}
}
