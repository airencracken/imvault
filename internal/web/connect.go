// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"

	"github.com/airencracken/comfylib/apiscope"
	"github.com/airencracken/comfylib/connect"
	"github.com/airencracken/comfylib/token"
	"github.com/airencracken/comfylib/ui"

	"imvault/internal/apikeys"
	"imvault/internal/store"
)

// setupConnect builds comfylib's connect provider, which lets a member give
// Overlook a read-only key with one approval instead of a copied one.
func (s *Server) setupConnect() error {
	read, _ := apikeys.Scopes.Lookup(apikeys.ScopeRead)
	provider, err := connect.NewProvider(connect.Config{
		App:       "imvault",
		Scopes:    []apiscope.Scope{read},
		Member:    s.connectMember,
		CSRF:      func(r *http.Request) (string, string) { return csrfField, s.connectCSRF(r) },
		CheckCSRF: s.checkConnectCSRF,
		Prompt:    s.connectPrompt,
		Confirm:   s.confirmConnect,
		Mint:      s.mintConnectKey,
		Stamp:     s.connectStamp,
		End:       s.endConnectKey,
		SignIn:    "/login",
		Cookie:    "imvault",
		Secure:    s.secureCookies,
		PlainHTTP: s.cfg.PlainHTTP,
		Page: connect.Page{
			Stylesheets: []string{"/static/css/app.css", "/static/comfyware/palettes.css", "/static/comfyware/components.css"},
			Palette:     func(*http.Request) ui.Palette { return ui.SiteDefault(s.branding().Palette, ui.Slate) },
		},
		Log: s.log,
	})
	if err != nil {
		return fmt.Errorf("web: %w", err)
	}
	s.connect = provider
	return nil
}

// connectMW answers connect's routes ahead of the session and CSRF checks,
// which the provider makes itself. Body limits and the semicolon rewrite still
// apply, so a password means the same here as on every other form.
func (s *Server) connectMW(next http.Handler) http.Handler {
	provider := s.requestLimitsMW(s.semicolonMW(s.connect))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.connect.Handles(r) {
			provider.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) connectMember(r *http.Request) (connect.Member, bool) {
	user, err := s.sessionUser(r)
	if err != nil {
		return connect.Member{}, false
	}
	return connect.Member{ID: user.ID, Name: user.Username}, true
}

// connectCSRF is the token of the request's session. The provider asks for it
// only once it has a signed-in member.
func (s *Server) connectCSRF(r *http.Request) string {
	c, err := r.Cookie(s.cookieName(r, sessionCookie))
	if err != nil {
		return ""
	}
	return sessionCSRFToken(c.Value)
}

func (s *Server) checkConnectCSRF(r *http.Request) bool {
	want := s.connectCSRF(r)
	return want != "" && subtle.ConstantTimeCompare([]byte(r.PostFormValue(csrfField)), []byte(want)) == 1
}

// connectPrompt asks for what the keys page would ask for: the password, or a
// provider confirmation from an account that has none.
func (s *Server) connectPrompt(r *http.Request, m connect.Member) (connect.Prompt, error) {
	user, err := s.store.UserByID(r.Context(), m.ID)
	if err != nil {
		return connect.Prompt{}, err
	}
	credentials := s.credentialsFor(r, user, "")
	switch {
	case credentials.PasswordSet:
		return connect.Prompt{Password: true}, nil
	case credentials.Reauthenticated:
		return connect.Prompt{}, nil
	case credentials.CanReauthenticate:
		return connect.Prompt{
			Blocked:   "This account has no password. Confirm it is you with " + s.oidc.Name() + " first.",
			LinkURL:   apiKeysPath + "?next=" + url.QueryEscape(s.connectAddress(r)),
			LinkLabel: "Confirm it is you",
		}, nil
	default:
		return connect.Prompt{Blocked: "This account has no password and no sign-in provider to confirm with. " +
			"Ask an administrator for a reset link to choose a password."}, nil
	}
}

// connectAddress is the approval page a request is for, so a confirmation can
// return to it.
func (s *Server) connectAddress(r *http.Request) string {
	values := r.URL.Query()
	if r.Method == http.MethodPost {
		values = r.PostForm
	}
	request, err := s.cfg.PlainHTTP.ParseRequest(values)
	if err != nil {
		return ""
	}
	return connect.Path + "?" + request.Values().Encode()
}

// confirmConnect applies the rule for making a key by hand, on the same
// sign-in budget.
func (s *Server) confirmConnect(r *http.Request, m connect.Member, password string) error {
	if retry, ok := s.allowLogin(r); !ok {
		return connect.Problem("Too many sign-in attempts. Please try again in " + strconv.Itoa(retry) + " seconds.")
	}
	user, err := s.store.UserByID(r.Context(), m.ID)
	if err != nil {
		return err
	}
	if err := s.checkCurrentPassword(r, user, password); err != nil {
		return connect.Problem(err.Error())
	}
	return nil
}

// mintConnectKey makes a key that can only read. The store refuses an account
// that was disabled after it approved.
func (s *Server) mintConnectKey(ctx context.Context, member int64, label string) (username, key string, err error) {
	const refused = connect.Problem("This account can no longer connect apps.")
	user, err := s.store.UserByID(ctx, member)
	if errors.Is(err, store.ErrNotFound) {
		return "", "", refused
	}
	if err != nil {
		return "", "", err
	}
	generated := apikeys.Generate()
	_, err = s.store.CreateAPIKey(ctx, member, label, generated.Prefix, generated.Hash, nil, apikeys.Scopes.MustGrant(apikeys.ScopeRead))
	if errors.Is(err, store.ErrNotFound) {
		return "", "", refused
	}
	if err != nil {
		return "", "", err
	}
	return user.Username, generated.Full, nil
}

// connectStamp changes whenever a member's keys are revoked, which ends an
// approval still waiting for its key. Every reset, from the command line too,
// stores a new password hash, even for an account that had no password of its
// own. Disabling also revokes keys but leaves the hash alone, so it is counted:
// only this process disables accounts, and it holds the waiting approvals.
func (s *Server) connectStamp(ctx context.Context, member int64) (string, error) {
	user, err := s.store.UserByID(ctx, member)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil // a deleted account matches no earlier stamp
	}
	if err != nil {
		return "", err
	}
	return token.Hash(fmt.Sprint(user.PasswordHash, " ", user.Disabled, " ", s.disableCount(member).Load())), nil
}

func (s *Server) disableCount(member int64) *atomic.Int64 {
	count, _ := s.disables.LoadOrStore(member, new(atomic.Int64))
	return count.(*atomic.Int64)
}

// countDisable ends the member's waiting approval for good, so enabling the
// account again does not revive it.
func (s *Server) countDisable(member int64) { s.disableCount(member).Add(1) }

// endConnectKey deletes the presented key. Its prefix only finds the row; the
// whole key has to match before anything is deleted.
func (s *Server) endConnectKey(ctx context.Context, presented string) error {
	prefix, ok := apikeys.Split(presented)
	if !ok {
		return nil
	}
	key, err := s.store.APIKeyByPrefix(ctx, prefix)
	if err == nil && apikeys.Verify(presented, key.KeyHash) {
		err = s.store.DeleteAPIKey(ctx, key.ID, key.UserID)
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}
