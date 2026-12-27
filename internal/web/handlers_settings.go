// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/comfylib/apiscope"

	"imvault/internal/apikeys"
	"imvault/internal/models"
	"imvault/internal/store"
)

// maxKeyLifetime bounds an optional key expiry, in days.
const maxKeyLifetimeDays = 3650

// handleAPIKeysPage lists the signed-in user's API keys.
func (s *Server) handleAPIKeysPage(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())

	keys, err := s.store.APIKeysByUser(r.Context(), user.ID)
	if err != nil {
		s.log.Error("api keys page: list", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	// A confirmation started from the page that sent the member here, such as
	// an Overlook approval, returns there.
	next := safeNext(r.URL.Query().Get("next"))
	if next == "" {
		next = apiKeysPath
	}

	s.renderPage(w, r, http.StatusOK, "api_keys", apiKeysView{
		base:        s.base(r, "API keys"),
		Keys:        keys,
		BaseURL:     s.absoluteURL(r, ""),
		Scopes:      apikeys.Scopes.Scopes(),
		Credentials: s.credentialsFor(r, user, next),
	})
}

// apiKeysPath is the keys page, where a provider confirmation returns to.
const apiKeysPath = "/settings/api-keys"

// handleAPIKeyCreate mints a key and returns the panel with the key shown once.
func (s *Server) handleAPIKeyCreate(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())

	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "That form couldn't be read. Please try again.")
		return
	}

	// A key outlives the session that makes it, so a session left open is not
	// enough: creating one asks for the current password, or a recent
	// provider confirmation for an account without one. The route shares the
	// sign-in rate limit, so the form cannot be used to guess the password.
	// The refusal is the panel itself, as the other refusals here are, so the
	// page swaps it in and keeps the ticked permissions.
	if err := s.checkCurrentPassword(r, user, r.PostFormValue("current_password")); err != nil {
		s.renderAPIKeysForm(w, r, err.Error(), r.PostForm["scopes"])
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = "Untitled key"
	}
	name = models.Truncate(name, 64)

	var expiresAt *time.Time
	if days, err := strconv.Atoi(strings.TrimSpace(r.FormValue("expires_days"))); err == nil && days > 0 {
		if days > maxKeyLifetimeDays {
			days = maxKeyLifetimeDays
		}
		e := time.Now().UTC().AddDate(0, 0, days)
		expiresAt = &e
	}

	chosen := r.PostForm["scopes"]
	scopes, err := apikeys.Scopes.Grant(chosen...)
	if err != nil {
		message := "Choose at least one permission for the key."
		if !errors.Is(err, apiscope.ErrNoScopes) {
			message = "That permission doesn't exist. Choose from the list."
		}
		s.renderAPIKeysForm(w, r, message, chosen)
		return
	}

	generated := apikeys.Generate()
	if _, err := s.store.CreateAPIKey(r.Context(), user.ID, name, generated.Prefix, generated.Hash, expiresAt, scopes); err != nil {
		s.log.Error("create api key", "error", err)
		s.renderAPIKeysPanel(w, r, "", "Could not create the key.")
		return
	}

	s.renderAPIKeysPanel(w, r, generated.Full, "")
}

// handleAPIKeyDelete revokes a key.
func (s *Server) handleAPIKeyDelete(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())

	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "That API key doesn't exist.")
		return
	}

	if err := s.store.DeleteAPIKey(r.Context(), id, user.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.renderAPIKeysPanel(w, r, "", "That key no longer exists.")
			return
		}
		s.log.Error("delete api key", "id", id, "error", err)
		s.renderAPIKeysPanel(w, r, "", "Could not revoke the key.")
		return
	}

	s.renderAPIKeysPanel(w, r, "", "")
}

// renderAPIKeysPanel re-renders the key list, optionally revealing a new key.
func (s *Server) renderAPIKeysPanel(w http.ResponseWriter, r *http.Request, newKey, message string) {
	s.renderKeys(w, r, apiKeysView{NewKey: newKey, Error: message})
}

// renderAPIKeysForm re-renders the panel with a refusal, keeping the
// permissions that were ticked so the member does not lose their choices.
func (s *Server) renderAPIKeysForm(w http.ResponseWriter, r *http.Request, message string, chosen []string) {
	ticked := make(map[string]bool, len(chosen))
	for _, name := range chosen {
		ticked[name] = true
	}
	s.renderKeys(w, r, apiKeysView{Error: message, Chosen: ticked})
}

// renderKeys fills in the account's keys and the scope choices, then renders
// the panel fragment.
func (s *Server) renderKeys(w http.ResponseWriter, r *http.Request, view apiKeysView) {
	user := currentUser(r.Context())

	keys, err := s.store.APIKeysByUser(r.Context(), user.ID)
	if err != nil {
		s.log.Error("api keys panel: list", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}

	view.base = s.base(r, "API keys")
	view.Keys = keys
	view.BaseURL = s.absoluteURL(r, "")
	view.Scopes = apikeys.Scopes.Scopes()
	view.Credentials = s.credentialsFor(r, user, apiKeysPath)
	s.renderPartial(w, r, "api_keys_panel", view)
}
