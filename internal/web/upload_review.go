package web

import (
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"imvault/internal/store"
)

const maxReviewHashes = 100

func (s *Server) handleUploadReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user := currentUser(r.Context())
	if !isFormEncoded(r) || r.ParseForm() != nil {
		writeAPIError(w, http.StatusBadRequest, "Could not read file fingerprints.")
		return
	}
	hashes := r.PostForm["sha256"]
	if len(hashes) == 0 || len(hashes) > maxReviewHashes {
		writeAPIError(w, http.StatusBadRequest, "Choose up to 100 file fingerprints per request.")
		return
	}
	for _, hash := range hashes {
		if decoded, err := hex.DecodeString(hash); err != nil || len(decoded) != 32 || hash != strings.ToLower(hash) {
			writeAPIError(w, http.StatusBadRequest, "Invalid file fingerprint.")
			return
		}
	}

	var duplicates []string
	for _, hash := range hashes {
		_, err := s.store.ActiveUploadByHash(r.Context(), user.ID, hash)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "Could not review existing uploads.")
			return
		}
		duplicates = append(duplicates, hash)
	}
	if duplicates == nil {
		duplicates = []string{}
	}
	writeJSON(w, http.StatusOK, struct {
		Duplicates []string `json:"duplicates"`
	}{duplicates})
}
