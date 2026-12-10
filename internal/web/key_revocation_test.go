// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// keyWorks reports whether a key still authenticates the API.
func keyWorks(t *testing.T, h *harness, key string) bool {
	t.Helper()
	resp, _ := h.apiDo(http.MethodGet, "/api/v1/me", key, nil, "")
	switch resp.StatusCode {
	case http.StatusOK:
		return true
	case http.StatusUnauthorized:
		return false
	}
	t.Fatalf("GET /api/v1/me = %d", resp.StatusCode)
	return false
}

// A key outlives the session that made it, so a session alone cannot make
// one: the form asks for the current password and refuses anything else.
func TestCreatingAKeyAsksForTheCurrentPassword(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	user := h.registerForm("alice")

	_, page := h.get("/settings/api-keys")
	if !strings.Contains(page, `name="current_password"`) {
		t.Error("the form does not ask for the current password")
	}

	for _, password := range [][]string{nil, {""}, {"not-my-password"}, {testPassword + " "}, {strings.ToUpper(testPassword)}, {"wrong", testPassword}} {
		form := url.Values{"csrf_token": {h.csrf()}, "name": {"widget"}, "scopes": {"read"}}
		if password != nil {
			form["current_password"] = password
		}
		resp, panel := h.postForm("/settings/api-keys", form)
		if resp.StatusCode != http.StatusOK || !strings.Contains(panel, "not your current password") || extractKey(panel) != "" {
			t.Errorf("password %q: %d %s", password, resp.StatusCode, truncate(panel))
		}
		if !strings.Contains(panel, `value="read" checked`) {
			t.Errorf("password %q: the ticked permissions were lost", password)
		}
	}
	if keys, err := h.store.APIKeysByUser(t.Context(), user.ID); err != nil || len(keys) != 0 {
		t.Fatalf("a key was created without the password: %d (%v)", len(keys), err)
	}

	_, panel := h.postForm("/settings/api-keys", url.Values{
		"csrf_token": {h.csrf()}, "name": {"widget"}, "scopes": {"read"}, "current_password": {testPassword},
	})
	secret := extractKey(panel)
	if secret == "" || !keyWorks(t, h, secret) {
		t.Fatalf("the right password did not create a working key: %s", truncate(panel))
	}
}

// An account that signs in only through a provider has no password to give,
// so it confirms at the provider first, as the other settings ask.
func TestProviderAccountConfirmsBeforeCreatingAKey(t *testing.T) {
	t.Parallel()
	idp := newFakeIDP(t)
	h := oidcHarness(t, idp)
	h.provisionAdmin("boss")
	s := providerAccount(t, h, idp, "sub-pat", "pat")
	pat, err := h.store.UserByUsername(t.Context(), "pat")
	if err != nil {
		t.Fatal(err)
	}

	_, page := s.get("/settings/api-keys")
	if strings.Contains(page, `name="current_password"`) || !strings.Contains(page, `action="/settings/reauth"`) {
		t.Error("the keys page does not offer provider confirmation in place of a password")
	}
	_, panel := s.post("/settings/api-keys", url.Values{"name": {"widget"}, "scopes": {"read"}, "current_password": {"anything"}})
	if !strings.Contains(panel, "Confirm it is you") || extractKey(panel) != "" {
		t.Fatalf("a key was created without confirming: %s", truncate(panel))
	}
	if keys, _ := h.store.APIKeysByUser(t.Context(), pat.ID); len(keys) != 0 {
		t.Fatal("a key was stored without confirming")
	}

	resp := reauthenticate(t, h, idp, s, "sub-pat", "/settings/api-keys")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/settings/api-keys") {
		t.Fatalf("confirmation = %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	_, panel = s.post("/settings/api-keys", url.Values{"name": {"widget"}, "scopes": {"read"}})
	if secret := extractKey(panel); secret == "" || !keyWorks(t, h, secret) {
		t.Fatalf("no working key after confirming: %s", truncate(panel))
	}
}

// Redeeming a reset link the member asked for revokes every key the account
// holds, along with its sessions. Someone else's keys are untouched.
func TestResetLinkRevokesAPIKeys(t *testing.T) {
	t.Parallel()
	h := newMailHarness(t)
	alice := h.seedUser("alice")
	bob := h.seedUser("bob")
	if err := h.store.SetEmail(t.Context(), alice.ID, "alice@example.com", false); err != nil {
		t.Fatal(err)
	}
	widget := h.seedKey(alice.ID, "widget", nil)
	uploader := h.seedKey(alice.ID, "uploader", nil)
	bobs := h.seedKey(bob.ID, "bob", nil)

	h.get("/")
	h.postForm("/forgot", url.Values{"csrf_token": {h.csrf()}, "identifier": {"alice"}})
	token := resetTokenFrom(t, h.mailer.last(t))

	// A refused attempt (the passwords differ) spends nothing and revokes nothing.
	h.postForm("/reset/"+token, url.Values{"csrf_token": {h.csrf()}, "password": {"brand-new-password"}, "password_confirm": {"different-password"}})
	if !keyWorks(t, h, widget) {
		t.Fatal("a refused reset revoked a key")
	}

	if resp, _ := h.postForm("/reset/"+token, url.Values{
		"csrf_token": {h.csrf()}, "password": {"brand-new-password"}, "password_confirm": {"brand-new-password"},
	}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset = %d, want 303", resp.StatusCode)
	}
	for name, key := range map[string]string{"widget": widget, "uploader": uploader} {
		if keyWorks(t, h, key) {
			t.Errorf("the %s key survived a reset", name)
		}
	}
	if !keyWorks(t, h, bobs) {
		t.Error("another member's key was revoked")
	}
}

// A reset link an administrator issues revokes the member's keys when the
// member uses it; the administrator's own keys are not affected.
func TestAdminIssuedResetRevokesAPIKeys(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	boss := h.provisionAdmin("boss")
	target := h.seedUser("alice")
	theirs := h.seedKey(target.ID, "widget", nil)
	mine := h.seedKey(boss.ID, "admin's", nil)

	_, page := h.postForm("/admin/users/"+itoa64(target.ID)+"/reset", url.Values{"csrf_token": {h.csrf()}})
	token := extractResetLink(t, page)
	if token == "" {
		t.Fatalf("no reset link: %s", truncate(page))
	}
	// Issuing the link is not yet a reset: the member may never use it.
	if !keyWorks(t, h, theirs) {
		t.Fatal("issuing a link revoked the member's key before it was used")
	}

	guest := h.newSession(t)
	if resp, _ := guest.post("/reset/"+token, url.Values{"password": {"brand-new-password"}, "password_confirm": {"brand-new-password"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset = %d, want 303", resp.StatusCode)
	}
	if keyWorks(t, h, theirs) {
		t.Error("the member's key survived an administrator's reset")
	}
	if !keyWorks(t, h, mine) {
		t.Error("the administrator's key was revoked")
	}
}

// Changing your own password, having given the current one, keeps your keys:
// a script's credentials stopping on an ordinary change would be surprising.
func TestOwnPasswordChangeKeepsAPIKeys(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	user := h.registerForm("alice")
	key := h.seedKey(user.ID, "widget", nil)
	if resp, _ := h.postForm("/settings/password", url.Values{
		"csrf_token": {h.csrf()}, "current_password": {testPassword},
		"password": {"brand-new-password"}, "password_confirm": {"brand-new-password"},
	}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("change password = %d", resp.StatusCode)
	}
	if !keyWorks(t, h, key) {
		t.Error("an ordinary password change revoked a key")
	}
}
