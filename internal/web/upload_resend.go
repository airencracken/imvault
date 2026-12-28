// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"regexp"
	"sync"
	"time"

	"imvault/internal/models"
	"imvault/internal/store"
)

// A browser may send an upload again when the reply is lost, on its own or
// because somebody presses Upload once more. The upload page gives every
// chosen file a random key, and a key that has already been saved answers with
// that file instead of saving a second one. Choosing a file again makes a new
// key, so a second copy made on purpose still works.

const (
	resendTTL = 6 * time.Hour
	// maxResends bounds the memory; the oldest keys go first.
	maxResends = 20_000
)

var uploadKeyPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type resendKey struct {
	owner int64
	key   string
}

type savedUpload struct {
	sha, file string
	// sharing is who could see it. Somebody who changes that and sends the
	// file again must get what they chose, so it is not a resend.
	sharing uploadOptions
	at      time.Time
}

// savedUploads remembers recent keys until a restart. After one, a resend is
// an ordinary upload, and Duplicates can find the copy.
type savedUploads struct {
	mu    sync.Mutex
	saved map[resendKey]savedUpload
	order []resendKey
}

func (u *savedUploads) add(key resendKey, saved savedUpload) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.saved == nil {
		u.saved = map[resendKey]savedUpload{}
	}
	if _, known := u.saved[key]; !known {
		u.order = append(u.order, key)
	}
	u.saved[key] = saved
	for len(u.order) > 0 && (len(u.order) > maxResends || saved.at.Sub(u.saved[u.order[0]].at) > resendTTL) {
		delete(u.saved, u.order[0])
		u.order = u.order[1:]
	}
}

func (u *savedUploads) find(key resendKey, sha string, sharing uploadOptions, now time.Time) (string, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	saved, ok := u.saved[key]
	return saved.file, ok && saved.sha == sha && saved.sharing == sharing && now.Sub(saved.at) <= resendTTL
}

// resentUpload returns the file an earlier try saved, or nil. The caller holds
// the lock on sha, so a try still in progress has finished by now.
func (s *Server) resentUpload(ctx context.Context, owner *int64, options uploadOptions, sha string) (*models.File, error) {
	if owner == nil || options.Key == "" {
		return nil, nil
	}
	id, ok := s.resends.find(resendKey{*owner, options.Key}, sha, options.sharing(), time.Now())
	if !ok {
		return nil, nil
	}
	file, err := s.store.FileByID(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, nil // it was deleted since
	case err != nil:
		return nil, errors.New("could not check for an earlier upload")
	case file.UserID == nil || *file.UserID != *owner:
		return nil, nil
	}
	return file, nil
}

// sharing is the part of the options that decides who sees what.
func (o uploadOptions) sharing() uploadOptions {
	return uploadOptions{Visibility: o.Visibility, ShowCamera: o.ShowCamera, ShowLocation: o.ShowLocation}
}

func (s *Server) rememberUpload(owner *int64, options uploadOptions, sha string, file *models.File) {
	if owner != nil && options.Key != "" && file != nil {
		s.resends.add(resendKey{*owner, options.Key}, savedUpload{sha: sha, file: file.ID, sharing: options.sharing(), at: time.Now()})
	}
}

// validUploadKeys accepts no keys, or one for each file.
func validUploadKeys(keys []string, files int) bool {
	if len(keys) == 0 {
		return true
	}
	if len(keys) != files {
		return false
	}
	for _, key := range keys {
		if !uploadKeyPattern.MatchString(key) {
			return false
		}
	}
	return true
}
