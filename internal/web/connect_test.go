// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/airencracken/comfylib/connect"
	"github.com/airencracken/comfylib/connect/connecttest"

	"imvault/internal/apikeys"
	"imvault/internal/config"
	"imvault/internal/store"
)

// connectFlow is one connection as Overlook starts it.
type connectFlow struct {
	flows   connect.Flows
	address string // the approval page, root-relative
}

func newConnectFlow(t *testing.T, h *harness) *connectFlow {
	t.Helper()
	f := &connectFlow{}
	target, err := f.flows.Begin("me", "overlook", "imvault", h.server.URL, connecttest.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.address = strings.TrimPrefix(target, h.server.URL)
	return f
}

// decide posts the approval form as a browser would, Origin included.
func (f *connectFlow) decide(t *testing.T, s *session, password string) (*http.Response, string) {
	t.Helper()
	u := mustParse(t, f.address)
	form := u.Query()
	form.Set("csrf_token", s.token())
	form.Set("decision", "allow")
	form.Set("current_password", password)
	req, err := http.NewRequest(http.MethodPost, s.h.server.URL+connect.Path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.h.server.URL)
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, resp.Body)
	return resp, readAll(t, resp.Body)
}

// exchange trades the code an approval returned.
func (f *connectFlow) exchange(t *testing.T, approved *http.Response) (connect.Access, error) {
	t.Helper()
	location := approved.Header.Get("Location")
	if !strings.HasPrefix(location, connecttest.Reader+connect.ReturnPath) {
		t.Fatalf("approval = %d -> %q", approved.StatusCode, location)
	}
	flow, code, err := f.flows.Return("me", mustParse(t, location).Query())
	if err != nil {
		t.Fatal(err)
	}
	return (&connect.Client{}).Exchange(t.Context(), flow, code)
}

func keyCount(t *testing.T, h *harness, userID int64) int {
	t.Helper()
	keys, err := h.store.APIKeysByUser(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return len(keys)
}

func TestConnectContract(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.registerForm("alice")
	connecttest.Check(t, connecttest.App{
		ID: "imvault", URL: h.server.URL, Member: h.client, Username: "alice", Password: testPassword,
		ReadPath: "/api/v1/me", SignIn: "/login",
		// What the command-line reset does, in whichever process it runs.
		ChangePassword: func(t *testing.T) { resetFor(t, h, alice.ID) },
	})
	if n := keyCount(t, h, alice.ID); n != 0 {
		t.Errorf("%d keys left behind", n)
	}
}

// The page promises reading and nothing else, and the key keeps that promise.
func TestConnectionOnlyReads(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.registerForm("alice")
	s := h.sessionFor(t, alice.ID)
	f := newConnectFlow(t, h)

	resp, page := s.get(f.address)
	if policy := resp.Header.Get("Content-Security-Policy"); !strings.Contains(policy, "form-action 'self' "+connecttest.Reader) {
		t.Errorf("policy %q does not let the form return to the reader", policy)
	}
	if got := resp.Header.Get("Referrer-Policy"); got != "same-origin" {
		t.Errorf("Referrer-Policy = %q; the browser would hide the form's origin", got)
	}
	for _, scope := range apikeys.Scopes.Scopes() {
		if shown := strings.Contains(html.UnescapeString(page), scope.Description); shown != (scope.Name == apikeys.ScopeRead) {
			t.Errorf("scope %s shown: %v", scope.Name, shown)
		}
	}

	approved, _ := f.decide(t, s, testPassword)
	if _, page := s.get(apiKeysPath); !strings.Contains(page, "connect Imvault from Overlook itself") {
		t.Error("the keys page does not mention connecting from Overlook")
	}
	access, err := f.exchange(t, approved)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := h.store.APIKeysByUser(t.Context(), alice.ID)
	if err != nil || len(keys) != 1 {
		t.Fatalf("%d keys, %v", len(keys), err)
	}
	if keys[0].Scopes != "read" || keys[0].ExpiresAt != nil || keys[0].Name != "Overlook (home.example.org)" {
		t.Errorf("stored key %+v", keys[0])
	}
	if resp, _ := h.apiJSON(http.MethodPost, "/api/v1/albums", access.Key, map[string]string{"title": "x"}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("the key made an album: %d", resp.StatusCode)
	}
}

func resetFor(t *testing.T, h *harness, userID int64) {
	t.Helper()
	if err := h.store.ResetPasswordFor(t.Context(), userID, mustHashPassword(t, "brand-new-password")); err != nil {
		t.Fatal(err)
	}
}

// Whatever revokes a member's keys also ends an approval waiting for one.
func TestRevokingKeysEndsAWaitingApproval(t *testing.T) {
	t.Parallel()
	setDisabled := func(t *testing.T, h *harness, id int64, value string) {
		t.Helper()
		h.postForm("/admin/users/"+itoa64(id)+"/disabled", url.Values{"csrf_token": {h.csrf()}, "disabled": {value}})
		if u, err := h.store.UserByID(t.Context(), id); err != nil || u.Disabled != (value == "1") {
			t.Fatalf("disabled=%s was not saved: %v", value, err)
		}
	}
	for name, tc := range map[string]struct {
		revoke func(*testing.T, *harness, int64)
		works  bool
	}{
		"nothing revoked": {func(*testing.T, *harness, int64) {}, true},
		"command line":    {resetFor, false},
		"same password again": {func(t *testing.T, h *harness, id int64) {
			if err := h.store.ResetPasswordFor(t.Context(), id, mustHashPassword(t, testPassword)); err != nil {
				t.Fatal(err)
			}
		}, false},
		"reset link": {func(t *testing.T, h *harness, id int64) {
			_, page := h.postForm("/admin/users/"+itoa64(id)+"/reset", url.Values{"csrf_token": {h.csrf()}})
			resp, _ := h.newSession(t).post("/reset/"+extractResetLink(t, page), url.Values{"password": {"brand-new-password"}, "password_confirm": {"brand-new-password"}})
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("reset = %d", resp.StatusCode)
			}
		}, false},
		"disabled and enabled again": {func(t *testing.T, h *harness, id int64) {
			setDisabled(t, h, id, "1")
			setDisabled(t, h, id, "0")
		}, false},
		"another member disabled": {func(t *testing.T, h *harness, _ int64) {
			setDisabled(t, h, h.seedUser("other").ID, "1")
		}, true},
		"account deleted": {func(t *testing.T, h *harness, id int64) {
			if _, err := h.store.DB().ExecContext(t.Context(), `DELETE FROM users WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			alice := h.registerForm("alice")
			s := h.sessionFor(t, alice.ID)
			h.jar, _ = newJar()
			h.client.Jar = h.jar
			h.provisionAdmin("boss")
			f := newConnectFlow(t, h)
			approved, _ := f.decide(t, s, testPassword)
			tc.revoke(t, h, alice.ID)
			if _, err := f.exchange(t, approved); (err == nil) != tc.works {
				t.Errorf("exchange: %v", err)
			}
			if n := keyCount(t, h, alice.ID); (n == 1) != tc.works {
				t.Errorf("%d keys", n)
			}
		})
	}
}

func TestStampNeverShowsThePasswordHash(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.registerForm("alice")
	stamp, err := h.srv.connectStamp(t.Context(), alice.ID)
	if err != nil || stamp == "" || strings.Contains(stamp, alice.PasswordHash) {
		t.Errorf("stamp %q, %v", stamp, err)
	}
}

func TestDisabledMemberGetsNoConnection(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.registerForm("alice")
	s := h.sessionFor(t, alice.ID)
	f := newConnectFlow(t, h)
	approved, _ := f.decide(t, s, testPassword)
	if err := h.store.SetUserDisabled(t.Context(), alice.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exchange(t, approved); err == nil {
		t.Error("a member disabled after approving got a key")
	}
	var problem connect.Problem
	if _, _, err := h.srv.mintConnectKey(t.Context(), alice.ID, "k"); !errors.As(err, &problem) {
		t.Errorf("mint = %v, want a message for the member", err)
	}
	if n := keyCount(t, h, alice.ID); n != 0 {
		t.Errorf("%d keys stored for a disabled member", n)
	}
	if resp, _ := s.get(f.address); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Errorf("a disabled member's approval page = %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestPendingMemberGetsNoConnection(t *testing.T) {
	t.Parallel()
	h, _ := joinHarness(t, mailOff)
	s, _, _ := h.askToJoin(t, "newbie", "hello")
	pending := h.pendingUser(t, "newbie")
	f := newConnectFlow(t, h)
	if resp, _ := s.get(f.address); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Errorf("approval page = %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	var problem connect.Problem
	if _, _, err := h.srv.mintConnectKey(t.Context(), pending.ID, "k"); !errors.As(err, &problem) {
		t.Errorf("mint = %v", err)
	}
	if n := keyCount(t, h, pending.ID); n != 0 {
		t.Errorf("%d keys stored for a pending member", n)
	}
}

func TestEndingAConnectionChecksTheWholeKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.seedUser("alice")
	key := h.seedScopedKey(alice.ID, "read")
	other := h.seedScopedKey(alice.ID, "read")
	prefix, _ := apikeys.Split(key)
	wrong := apikeys.Scheme + "_" + prefix + "_" + strings.Repeat("a", len(key)-len(apikeys.Scheme)-len(prefix)-2)

	client := &connect.Client{}
	for name, presented := range map[string]string{"wrong secret": wrong, "unknown": apikeys.Generate().Full, "malformed": "nonsense"} {
		if err := client.End(t.Context(), h.server.URL, presented); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := keyCount(t, h, alice.ID); n != 2 {
		t.Fatalf("%d keys left, want 2", n)
	}
	if err := client.End(t.Context(), h.server.URL, key); err != nil {
		t.Fatal(err)
	}
	if keyWorks(t, h, key) || !keyWorks(t, h, other) {
		t.Error("ending a connection did not delete exactly its key")
	}
}

// Guesses on the approval page and on the keys page come out of one budget.
func TestConnectSharesTheKeyPagesGuessLimit(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(c *config.Config) {
		c.LoginRatePerHour = 1
		c.LoginBurst = 3
	})
	alice := h.registerForm("alice") // spends one
	s := h.sessionFor(t, alice.ID)
	f := newConnectFlow(t, h)

	if resp, body := f.decide(t, s, "wrong"); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "not your current password") {
		t.Fatalf("wrong password = %d %s", resp.StatusCode, truncate(body))
	}
	if resp, _ := s.post("/settings/api-keys", url.Values{"scopes": {"read"}, "current_password": {"wrong"}}); resp.StatusCode != http.StatusOK {
		t.Fatalf("keys page = %d", resp.StatusCode)
	}
	resp, body := f.decide(t, s, testPassword)
	if resp.Header.Get("Location") != "" || !strings.Contains(body, "Too many sign-in attempts") {
		t.Errorf("past the limit = %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// An account with no password confirms at its provider and comes back to the
// approval it was in the middle of.
func TestProviderAccountConfirmsBeforeConnecting(t *testing.T) {
	t.Parallel()
	idp := newFakeIDP(t)
	h := oidcHarness(t, idp)
	h.provisionAdmin("boss")
	s := providerAccount(t, h, idp, "sub-pat", "pat")
	f := newConnectFlow(t, h)

	_, page := s.get(f.address)
	if strings.Contains(page, `name="current_password"`) || strings.Contains(page, `value="allow"`) {
		t.Error("the page can be approved without confirming")
	}
	resp, body := f.decide(t, s, "anything")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("approved without confirming: %d", resp.StatusCode)
	}
	if err := h.srv.confirmConnect(httptest.NewRequest(http.MethodPost, connect.Path, nil), connect.Member{ID: h.pendingUser(t, "pat").ID}, ""); err == nil {
		t.Error("the check itself passed without confirming")
	}

	link := regexp.MustCompile(`<a href="([^"]+)">Confirm it is you</a>`)
	for name, shown := range map[string]string{"asked": page, "refused": body} {
		m := link.FindStringSubmatch(shown)
		if m == nil {
			t.Fatalf("%s: no link to confirm: %s", name, shown)
		}
		_, keysPage := s.get(html.UnescapeString(m[1]))
		next := regexp.MustCompile(`name="next" value="([^"]+)"`).FindStringSubmatch(keysPage)
		if next == nil || html.UnescapeString(next[1]) != f.address {
			t.Fatalf("%s: the confirmation returns to %q, want %q", name, next, f.address)
		}
	}

	back := reauthenticate(t, h, idp, s, "sub-pat", f.address).Header.Get("Location")
	if _, page = s.get(back); !strings.Contains(page, `value="allow"`) || strings.Contains(page, `name="current_password"`) {
		t.Fatalf("after confirming, %s shows %s", back, page)
	}
	approved, _ := f.decide(t, s, "")
	if access, err := f.exchange(t, approved); err != nil || access.Username != "pat" {
		t.Errorf("exchange = %q, %v", access.Username, err)
	}

	// A reset gives the account its first password, and ends an approval too.
	f = newConnectFlow(t, h)
	approved, _ = f.decide(t, s, "")
	resetFor(t, h, h.pendingUser(t, "pat").ID)
	if _, err := f.exchange(t, approved); err == nil {
		t.Error("an approval outlived a provider account's reset")
	}
}

func TestAccountWithNoWayToConfirmIsBlocked(t *testing.T) {
	t.Parallel()
	idp := newFakeIDP(t)
	h := oidcHarness(t, idp)
	h.provisionAdmin("boss")
	s := providerAccount(t, h, idp, "sub-pat", "pat")
	if _, err := h.store.DB().ExecContext(t.Context(), `DELETE FROM user_identities`); err != nil {
		t.Fatal(err)
	}
	_, page := s.get(newConnectFlow(t, h).address)
	if !strings.Contains(page, "Ask an administrator for a reset link") || strings.Contains(page, `value="allow"`) {
		t.Errorf("page: %s", page)
	}
}

// Every way to finish signing in returns to the approval page.
func TestSignInReturnsToTheApprovalPage(t *testing.T) {
	t.Parallel()
	h := newMailHarness(t)
	alice := h.registerForm("alice")
	returns := func(t *testing.T, f *connectFlow, resp *http.Response) {
		t.Helper()
		got := mustParse(t, resp.Header.Get("Location"))
		for name, want := range mustParse(t, f.address).Query() {
			if got.Path != connect.Path || got.Query().Get(name) != want[0] {
				t.Fatalf("signed in to %q, want %q", got, f.address)
			}
		}
	}
	// visitor is somebody signed out who was sent to sign in.
	visitor := func(t *testing.T) (*session, *connectFlow) {
		t.Helper()
		s, f := h.newSession(t), newConnectFlow(t, h)
		if resp, _ := s.get(f.address); resp.Header.Get("Location") != "/login" {
			t.Fatalf("signed out, sent to %q", resp.Header.Get("Location"))
		}
		return s, f
	}

	s, f := visitor(t)
	resp, _ := s.signInTo("alice", testPassword, "")
	returns(t, f, resp)
	if resp, _ := s.get(resp.Header.Get("Location")); resp.StatusCode != http.StatusOK {
		t.Errorf("approval page after sign-in = %d", resp.StatusCode)
	}

	s, _ = visitor(t)
	if resp, _ := s.post("/login", url.Values{"username": {"alice"}, "password": {testPassword}, "next": {"/albums"}}); resp.Header.Get("Location") != "/albums" {
		t.Errorf("an explicit next lost to the approval: %q", resp.Header.Get("Location"))
	}

	s, f = visitor(t)
	resp, _ = s.post("/register", url.Values{"username": {"newcomer"}, "password": {testPassword}})
	returns(t, f, resp)

	s, f = visitor(t)
	if err := h.store.SetEmail(t.Context(), alice.ID, "alice@example.com", false); err != nil {
		t.Fatal(err)
	}
	s.post("/forgot", url.Values{"identifier": {"alice"}})
	resp, _ = s.post("/reset/"+resetTokenFrom(t, h.mailer.last(t)), url.Values{"password": {testPassword}, "password_confirm": {testPassword}})
	returns(t, f, resp)

	// The shared sign-in hook reports where to go.
	f = newConnectFlow(t, h)
	r := httptest.NewRequest(http.MethodGet, "http://example.org/auth/shared/callback", nil)
	r.AddCookie(&http.Cookie{Name: "imvault_connect", Value: url.QueryEscape(mustParse(t, f.address).RawQuery)})
	destination, err := h.srv.sharedSignIn(httptest.NewRecorder(), r, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	returns(t, f, &http.Response{Header: http.Header{"Location": {destination}}})

	h.enableTwoFactorFor(t, alice.ID)
	for name, code := range map[string]string{"code": h.totpCodeFor(t, alice.ID), "recovery code": h.recoveryCodesFor(t, alice.ID)[0]} {
		s, f = visitor(t)
		resp, _ = s.signInTo("alice", testPassword, code)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("%s sign-in = %d", name, resp.StatusCode)
		}
		returns(t, f, resp)
	}
}

func TestProviderSignInReturnsToTheApprovalPage(t *testing.T) {
	t.Parallel()
	idp := newFakeIDP(t)
	h := oidcHarness(t, idp)
	h.provisionAdmin("boss")
	providerAccount(t, h, idp, "sub-pat", "pat")
	s, f := h.newSession(t), newConnectFlow(t, h)
	s.get(f.address)
	resp := h.callback(t, idp, s.client, h.authorize(t, s.client, ""))
	if got := resp.Header.Get("Location"); mustParse(t, got).Query().Get("state") != mustParse(t, f.address).Query().Get("state") {
		t.Errorf("signed in to %q, want %q", got, f.address)
	}
}

// Requests nobody honest would make change nothing and never fail the server.
func TestConnectSurvivesHostileRequests(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.registerForm("alice")
	s := h.sessionFor(t, alice.ID)
	good := mustParse(t, newConnectFlow(t, h).address).Query()
	for name, change := range map[string][2]string{
		"another reader":   {"reader", "tidings"},
		"plain HTTP":       {"from", "http://home.example.org"},
		"credentials":      {"from", "https://user:pass@home.example.org"},
		"script address":   {"from", "javascript:alert(1)"},
		"header injection": {"from", "https://home.example.org\r\nX: y"},
		"short state":      {"state", "x"},
		"long challenge":   {"challenge", strings.Repeat("a", 5000)},
	} {
		q := url.Values{}
		for k, v := range good {
			q[k] = v
		}
		q.Set(change[0], change[1])
		if resp, _ := s.get(connect.Path + "?" + q.Encode()); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, resp.StatusCode)
		}
	}
	for _, path := range []string{connect.TokenPath, connect.EndPath} {
		resp, body := h.apiDo(http.MethodPost, path, "", strings.NewReader(`{"code":"x"}`), "application/json")
		if resp.StatusCode < 400 || resp.StatusCode >= 500 {
			t.Errorf("%s = %d %s", path, resp.StatusCode, body)
		}
	}
	if n := keyCount(t, h, alice.ID); n != 0 {
		t.Errorf("%d keys made", n)
	}
}

func TestCreateAPIKeyRefusesADisabledAccount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.seedUser("alice")
	if err := h.store.SetUserDisabled(t.Context(), alice.ID, true); err != nil {
		t.Fatal(err)
	}
	gen := apikeys.Generate()
	if _, err := h.store.CreateAPIKey(t.Context(), alice.ID, "k", gen.Prefix, gen.Hash, nil, apikeys.Scopes.All()); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("create = %v, want ErrNotFound", err)
	}
}

func TestConnectOnAHomeNetwork(t *testing.T) {
	t.Parallel()
	for mode, allowed := range map[connect.PlainHTTP]bool{connect.ThisMachine: false, connect.HomeNetwork: true} {
		h := newHarnessWith(t, func(c *config.Config) { c.PlainHTTP = mode })
		h.registerForm("alice")
		connecttest.CheckHome(t, connecttest.App{ID: "imvault", SignIn: "/login", URL: h.server.URL, Member: h.client}, allowed)
	}
}

// An account without a password goes to its provider and back to the page.
func TestConnectAddressKeepsAHomeRequest(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(c *config.Config) { c.PlainHTTP = connect.HomeNetwork })
	target, err := (&connect.Flows{PlainHTTP: connect.HomeNetwork}).Begin("me", "overlook", "imvault", h.server.URL, connecttest.HomeReader)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, target, nil)
	if got := h.srv.connectAddress(r); got != r.URL.RequestURI() {
		t.Errorf("came back to %q, want %q", got, r.URL.RequestURI())
	}
}
