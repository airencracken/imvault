// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/airencracken/comfylib/join"
	"github.com/airencracken/comfylib/join/jointest"

	"imvault/internal/apikeys"
	"imvault/internal/models"
	"imvault/internal/store"
)

// joinPassword meets the shared password rule.
const joinPassword = "requester password 1"

var (
	joinCSRFPattern    = regexp.MustCompile(`name="` + join.CSRFField + `" value="([^"]+)"`)
	joinRequestPattern = regexp.MustCompile(`name="request" value="([0-9]+\.[0-9a-f]{32})"`)
)

// joinHarness is an instance taking requests to join, with an administrator
// named boss signed in on the harness client.
func joinHarness(t *testing.T, mode mailMode) (*harness, *models.User) {
	t.Helper()
	h := newHarnessFull(t, nil, mode)
	admin := h.provisionAdmin("boss")
	h.setPolicy(t, models.Settings{SignupMode: join.ModeRequests, AllowAnonymousUploads: true})
	return h, admin
}

func joinCSRF(t *testing.T, page string) string {
	t.Helper()
	m := joinCSRFPattern.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no %s on the page: %s", join.CSRFField, page[strings.Index(page, "<main"):])
	}
	return m[1]
}

// askToJoin sends the request form from a fresh browser.
func (h *harness) askToJoin(t *testing.T, username, message string) (*session, *http.Response, string) {
	t.Helper()
	s := h.newSession(t)
	resp, form := s.get("/join")
	if resp.StatusCode != http.StatusOK {
		return s, resp, form
	}
	resp, body := s.post("/join", url.Values{
		join.CSRFField: {joinCSRF(t, form)}, "username": {username},
		"password": {joinPassword}, "confirm": {joinPassword}, "message": {message},
	})
	return s, resp, body
}

// pendingUser is the waiting account with the username.
func (h *harness) pendingUser(t *testing.T, username string) *models.User {
	t.Helper()
	u, err := h.store.UserByUsername(t.Context(), username)
	if err != nil {
		t.Fatalf("no account %s: %v", username, err)
	}
	return u
}

// privileged reports whether an account is an administrator, a moderator or
// may invite.
func privileged(t *testing.T, st *store.Store, id int64) bool {
	t.Helper()
	u, err := st.UserByID(t.Context(), id)
	return err == nil && (u.Role != models.RoleMember || u.CanInvite)
}

func TestJoinStoreContract(t *testing.T) {
	var mu sync.Mutex
	servers := map[join.Store]*Server{}
	server := func(s join.Store) *Server {
		mu.Lock()
		defer mu.Unlock()
		return servers[s]
	}
	jointest.CheckStore(t, jointest.StoreSetup{
		Open: func(t *testing.T) (join.Store, int64) {
			h := newHarnessTransport(t, nil, mailOff, false)
			existing, err := h.store.CreateUser(t.Context(), store.NewUser{
				Username: jointest.Existing, PasswordHash: mustHashPassword(t, jointest.ExistingPassword),
			})
			if err != nil {
				t.Fatal(err)
			}
			st := h.store.JoinRequests(0)
			mu.Lock()
			servers[st] = h.srv
			mu.Unlock()
			return st, existing.ID
		},
		Hash: hashPassword,
		// The real sign-in check, which handleLogin uses.
		Authenticate: func(t *testing.T, s join.Store, username, password string) (int64, error) {
			u, err := server(s).passwordAccount(context.Background(), username, password)
			if u == nil {
				return 0, err
			}
			return u.ID, err
		},
		Privileged: func(t *testing.T, s join.Store, id int64) bool { return privileged(t, server(s).store, id) },
		IdentityOwner: func(t *testing.T, s join.Store, identity join.Identity) (int64, bool) {
			var id int64
			err := server(s).store.DB().QueryRowContext(t.Context(),
				`SELECT user_id FROM user_identities WHERE issuer = ? AND subject = ?`, identity.Issuer, identity.Subject).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				return 0, false
			}
			if err != nil {
				t.Fatal(err)
			}
			return id, true
		},
	})
}

// signInThrough signs in through the real /login route on handler, as the
// jointest browser would, and returns every cookie set.
func signInThrough(t *testing.T, handler http.Handler, username, password string) []*http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://join.test/login", nil))
	cookies := rec.Result().Cookies()
	token := ""
	for _, c := range cookies {
		if c.Name == csrfCookie {
			token = c.Value
		}
	}
	form := url.Values{csrfField: {token}, "username": {username}, "password": {password}}
	req := httptest.NewRequest(http.MethodPost, "http://join.test/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://join.test")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return append(cookies, rec.Result().Cookies()...)
}

// plantAPIKey inserts a key row for any account, the pending ones included,
// by lifting the database's refusal for the one insert. It stands in for a
// missed check elsewhere: the key must still not work.
func plantAPIKey(t *testing.T, st *store.Store, id int64) string {
	t.Helper()
	ctx := t.Context()
	db := st.DB()
	var ddl string
	if err := db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = 'api_keys_refuse_pending'`).Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DROP TRIGGER api_keys_refuse_pending`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.ExecContext(context.Background(), ddl); err != nil {
			t.Fatal(err)
		}
	}()
	gen := apikeys.Generate()
	if _, err := db.ExecContext(ctx, `INSERT INTO api_keys (user_id, name, prefix, key_hash, created_at, scopes) VALUES (?, 'planted', ?, ?, ?, ?)`,
		id, gen.Prefix, gen.Hash, time.Now().Unix(), apikeys.Scopes.All().String()); err != nil {
		t.Fatal(err)
	}
	return gen.Full
}

func TestJoinRoutesContract(t *testing.T) {
	h, admin := joinHarness(t, mailOff)
	h.seedUser("secretcousin")
	handler := h.srv.Handler()
	jointest.CheckRoutes(t, jointest.RoutesSetup{
		Handler:  handler,
		Requests: h.srv.joinRequests,
		Pages:    h.srv.joinPagesPlain,
		Open: func(t *testing.T) {
			h.setPolicy(t, models.Settings{SignupMode: join.ModeRequests, AllowAnonymousUploads: true})
			// The contract sends six requests from one address.
			if err := h.store.SetJoinLimits(t.Context(), join.Limits{Waiting: 50, PerHour: 60}); err != nil {
				t.Fatal(err)
			}
		},
		SignIn: func(t *testing.T, username, password string) []*http.Cookie {
			return signInThrough(t, handler, username, password)
		},
		MemberRoutes: []string{"/recent", "/gallery", "/albums", "/favorites", "/trash", "/settings/account",
			"/settings/api-keys", "/settings/password", "/share-links", "/invites", "/admin/requests", "/admin/users"},
		APIRoutes: []jointest.Route{{Method: "GET", Path: "/api/v1/me"}, {Method: "GET", Path: "/api/v1/files"},
			{Method: "GET", Path: "/api/v1/albums"}, {Method: "GET", Path: "/api/v1/tags"}},
		APICredential: func(t *testing.T, id int64) func(*http.Request) {
			key := plantAPIKey(t, h.store, id)
			return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+key) }
		},
		Owner:      admin.ID,
		Privileged: func(t *testing.T, id int64) bool { return privileged(t, h.store, id) },
		Advance:    func(t *testing.T, d time.Duration) { h.srv.joinOffset.Add(int64(d)) },
		Forbidden:  []string{"secretcousin", "boss"},
	})
}

// memberRoutePattern matches every route behind a sign-in wrapper.
var memberRoutePattern = regexp.MustCompile(`mux\.HandleFunc\("(GET|POST) ([^"]+)", s\.require(?:User|Admin|Moderator|Inviter)\(`)

// Every member route, read from the routing table, sends a browser holding a
// waiting ticket to the waiting page, for reads and for posts alike.
func TestAPendingAccountOnEveryMemberRouteSeesOnlyTheWaitingPage(t *testing.T) {
	h, _ := joinHarness(t, mailOff)
	waiting, resp, _ := h.askToJoin(t, "waiter", "hello")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/join/waiting" {
		t.Fatalf("asking = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	source, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := memberRoutePattern.FindAllStringSubmatch(string(source), -1)
	if len(routes) < 80 {
		t.Fatalf("found only %d member routes; the pattern no longer matches server.go", len(routes))
	}
	for _, m := range routes {
		method, path := m[1], concretePath(m[2])
		var resp *http.Response
		if method == http.MethodGet {
			resp, _ = waiting.get(path)
		} else {
			resp, _ = waiting.post(path, url.Values{})
		}
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/join/waiting" {
			t.Errorf("%s %s = %d to %q, want 303 to the waiting page", method, path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	// The same, signed in later with the password.
	later := h.newSession(t)
	resp, _ = later.post("/login", url.Values{"username": {"waiter"}, "password": {joinPassword}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/join/waiting" {
		t.Fatalf("signing in while pending = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if later.signedIn() {
		t.Fatal("a pending account got a member session")
	}
	// An htmx request is redirected the htmx way.
	req, err := http.NewRequest(http.MethodGet, h.server.URL+"/gallery", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("HX-Request", "true")
	hx, err := later.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, hx.Body)
	if hx.Header.Get("HX-Redirect") != "/join/waiting" {
		t.Errorf("htmx while pending: HX-Redirect = %q", hx.Header.Get("HX-Redirect"))
	}
}

func TestAskToJoinWaitsForApproval(t *testing.T) {
	h, admin := joinHarness(t, mailOff)
	member := h.seedUser("cousin")
	requester, resp, _ := h.askToJoin(t, "newcomer", "I'm <b>Sam</b>, Ada's friend.")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/join/waiting" {
		t.Fatalf("asking = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, page := requester.get("/join/waiting"); resp.StatusCode != 200 || !strings.Contains(page, "waiting for an owner to approve it") {
		t.Fatalf("waiting page = %d: %s", resp.StatusCode, truncate(page))
	}
	pending := h.pendingUser(t, "newcomer")
	if !pending.Pending || pending.Role != models.RoleMember || pending.CanInvite || pending.Email != "" {
		t.Fatalf("the pending account is not a bare waiting member: %+v", pending)
	}

	// The badge is beside the Admin link on every page an administrator
	// sees, and nowhere for anybody else.
	adminSession := h.sessionFor(t, admin.ID)
	badge := string(join.Badge(1))
	for _, path := range []string{"/albums", "/gallery", "/settings/account"} {
		if _, page := adminSession.get(path); !strings.Contains(page, badge) || !strings.Contains(page, `href="/admin/requests"`) {
			t.Errorf("no request badge for the administrator on %s", path)
		}
	}
	if _, page := h.sessionFor(t, member.ID).get("/gallery"); strings.Contains(page, "comfy-join-badge") {
		t.Error("an ordinary member sees the request badge")
	}
	// The count itself is for administrators only, whatever a template does
	// with it.
	if n := h.srv.joinRequestCount(t.Context(), member); n != 0 {
		t.Errorf("a member's request count = %d, want 0", n)
	}
	if n := h.srv.joinRequestCount(t.Context(), nil); n != 0 {
		t.Errorf("a visitor's request count = %d, want 0", n)
	}
	if n := h.srv.joinRequestCount(t.Context(), admin); n != 1 {
		t.Errorf("the administrator's request count = %d, want 1", n)
	}

	// The queue shows the request, escaped.
	_, queue := adminSession.get("/admin/requests")
	if !strings.Contains(queue, "newcomer") || !strings.Contains(queue, "I&#39;m &lt;b&gt;Sam&lt;/b&gt;, Ada&#39;s friend.") || strings.Contains(queue, "<b>Sam</b>") {
		t.Fatalf("the queue does not show the request safely: %s", truncate(queue))
	}
	field := joinRequestPattern.FindStringSubmatch(queue)
	if field == nil {
		t.Fatal("no decision field in the queue")
	}

	resp, _ = adminSession.post("/admin/requests", url.Values{"request": {field[1]}, "decision": {"approve"}})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/admin/requests") {
		t.Fatalf("approve = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// A replayed approval changes nothing.
	if resp, page := adminSession.post("/admin/requests", url.Values{"request": {field[1]}, "decision": {"approve"}}); resp.StatusCode != http.StatusConflict || !strings.Contains(page, "no longer waiting") {
		t.Errorf("a replayed approval = %d", resp.StatusCode)
	}
	if resp, _ := adminSession.post("/admin/requests", url.Values{"request": {field[1]}, "decision": {"decline"}}); resp.StatusCode != http.StatusConflict {
		t.Errorf("a decline replayed on the approved member = %d, want 409", resp.StatusCode)
	}

	approved := h.pendingUser(t, "newcomer")
	if approved.Pending || !approved.JoinedByRequest || approved.Role != models.RoleMember || approved.CanInvite {
		t.Fatalf("the approved account is not an ordinary member: %+v", approved)
	}
	if _, page := requester.get("/join/waiting"); !strings.Contains(page, "approved") {
		t.Error("the waiting page does not say the request was approved")
	}
	signedIn := h.newSession(t)
	if resp, _ := signedIn.post("/login", url.Values{"username": {"newcomer"}, "password": {joinPassword}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("the approved member cannot sign in: %d", resp.StatusCode)
	}
	if !signedIn.signedIn() {
		t.Fatal("the approved member has no session")
	}
	if _, page := adminSession.get("/gallery"); strings.Contains(page, "comfy-join-badge") {
		t.Error("the badge outlived the last request")
	}
	// The member's admin entry carries the record.
	if _, page := adminSession.get("/admin/users"); !strings.Contains(page, "Joined by request") || !strings.Contains(page, "approved by <bdi class=\"comfy-join-username\">boss</bdi>") {
		t.Errorf("the admin entry has no join record: %s", truncate(page))
	}
}

func TestDeclineDeletesTheRequest(t *testing.T) {
	h, admin := joinHarness(t, mailOff)
	h.askToJoin(t, "stranger", "")
	adminSession := h.sessionFor(t, admin.ID)
	_, queue := adminSession.get("/admin/requests")
	field := joinRequestPattern.FindStringSubmatch(queue)
	if field == nil {
		t.Fatal("no decision field in the queue")
	}
	if resp, _ := adminSession.post("/admin/requests", url.Values{"request": {field[1]}, "decision": {"decline"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("decline = %d", resp.StatusCode)
	}
	if _, err := h.store.UserByUsername(t.Context(), "stranger"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the declined account still exists: %v", err)
	}
	s := h.newSession(t)
	if resp, _ := s.post("/login", url.Values{"username": {"stranger"}, "password": {joinPassword}}); resp.StatusCode == http.StatusSeeOther {
		t.Error("a declined account signed in")
	}
	// The username is free again.
	if _, resp, _ := h.askToJoin(t, "stranger", ""); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("the declined username is still taken: %d", resp.StatusCode)
	}
}

func TestJoinDecisionsAreGuarded(t *testing.T) {
	h, admin := joinHarness(t, mailOff)
	member := h.seedUser("cousin")
	h.askToJoin(t, "asker", "")
	pending := h.pendingUser(t, "asker")
	adminSession := h.sessionFor(t, admin.ID)
	_, queue := adminSession.get("/admin/requests")
	field := joinRequestPattern.FindStringSubmatch(queue)[1]

	if status := postWithoutCSRF(t, adminSession, "/admin/requests", url.Values{"request": {field}, "decision": {"approve"}}); status != http.StatusForbidden {
		t.Errorf("a decision without the CSRF token = %d, want 403", status)
	}
	if resp, _ := h.sessionFor(t, member.ID).post("/admin/requests", url.Values{"request": {field}, "decision": {"approve"}}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a member's decision = %d, want 403", resp.StatusCode)
	}
	spoofs := map[string]int{
		// Somebody else's id, or the right id with a guessed nonce.
		itoa64(member.ID) + "." + strings.Repeat("a", 32):  http.StatusConflict,
		itoa64(pending.ID) + "." + strings.Repeat("b", 32): http.StatusConflict,
		itoa64(admin.ID) + "." + strings.Repeat("c", 32):   http.StatusConflict,
		"99999." + strings.Repeat("d", 32):                 http.StatusConflict,
		itoa64(pending.ID):                                 http.StatusBadRequest,
		"-1." + strings.Repeat("a", 32):                    http.StatusBadRequest,
		"0x10." + strings.Repeat("a", 32):                  http.StatusBadRequest,
		itoa64(pending.ID) + "." + strings.Repeat("A", 32): http.StatusBadRequest,
		strings.Repeat("9", 4096):                          http.StatusBadRequest,
	}
	for value, want := range spoofs {
		for _, decision := range []string{"approve", "decline"} {
			if resp, _ := adminSession.post("/admin/requests", url.Values{"request": {value}, "decision": {decision}}); resp.StatusCode != want {
				t.Errorf("%s %q = %d, want %d", decision, truncate(value), resp.StatusCode, want)
			}
		}
	}
	for _, form := range []url.Values{
		{"request": {field}, "decision": {"promote"}},
		{"request": {field}},
		{"request": {field, field}, "decision": {"approve"}},
		{"request": {field}, "decision": {"approve", "decline"}},
	} {
		if resp, _ := adminSession.post("/admin/requests", form); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("a malformed decision %v = %d, want 400", form, resp.StatusCode)
		}
	}
	// Nothing above changed anybody.
	if u := h.pendingUser(t, "asker"); !u.Pending {
		t.Fatal("a refused decision approved the request")
	}
	for _, id := range []int64{member.ID, admin.ID} {
		if u, err := h.store.UserByID(t.Context(), id); err != nil || u.Pending || u.Disabled {
			t.Fatalf("a refused decision changed account %d: %+v, %v", id, u, err)
		}
	}
}

func TestJoinLimitsForm(t *testing.T) {
	h, admin := joinHarness(t, mailOff)
	adminSession := h.sessionFor(t, admin.ID)
	_, page := adminSession.get("/admin/requests")
	for _, want := range []string{`action="/admin/requests/limits"`, `name="waiting_limit"`, `name="hourly_limit"`, `value="50"`, `value="5"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the limits form lacks %q", want)
		}
	}
	for _, bad := range []url.Values{
		{"waiting_limit": {"0"}, "hourly_limit": {"5"}},
		{"waiting_limit": {"1001"}, "hourly_limit": {"5"}},
		{"waiting_limit": {"50"}, "hourly_limit": {"61"}},
		{"waiting_limit": {"50"}, "hourly_limit": {"0"}},
		{"waiting_limit": {"fifty"}, "hourly_limit": {"5"}},
		{"waiting_limit": {"٥٠"}, "hourly_limit": {"5"}},
		{"waiting_limit": {"50", "60"}, "hourly_limit": {"5"}},
	} {
		if resp, _ := adminSession.post("/admin/requests/limits", bad); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("limits %v = %d, want 400", bad, resp.StatusCode)
		}
	}
	if limits, err := h.store.JoinLimits(t.Context()); err != nil || limits != join.DefaultLimits() {
		t.Fatalf("a refused form changed the limits: %+v, %v", limits, err)
	}
	if status := postWithoutCSRF(t, adminSession, "/admin/requests/limits", url.Values{"waiting_limit": {"7"}, "hourly_limit": {"3"}}); status != http.StatusForbidden {
		t.Errorf("limits without the CSRF token = %d", status)
	}
	if resp, _ := h.sessionFor(t, h.seedUser("cousin").ID).post("/admin/requests/limits", url.Values{"waiting_limit": {"7"}, "hourly_limit": {"3"}}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a member's limits = %d", resp.StatusCode)
	}
	if resp, _ := adminSession.post("/admin/requests/limits", url.Values{"waiting_limit": {"1"}, "hourly_limit": {"60"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("saving limits = %d", resp.StatusCode)
	}
	if limits, err := h.store.JoinLimits(t.Context()); err != nil || limits != (join.Limits{Waiting: 1, PerHour: 60}) {
		t.Fatalf("limits not saved: %+v, %v", limits, err)
	}
	// The cap pauses the form, and refuses a form loaded before it filled.
	late := h.newSession(t)
	_, form := late.get("/join")
	token := joinCSRF(t, form)
	if _, resp, _ := h.askToJoin(t, "first", ""); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("first request = %d", resp.StatusCode)
	}
	if _, page := late.get("/join"); !strings.Contains(page, "paused") || strings.Contains(page, `name="username"`) {
		t.Error("the full queue does not pause the form")
	}
	if resp, _ := late.post("/join", url.Values{join.CSRFField: {token}, "username": {"second"}, "password": {joinPassword}, "confirm": {joinPassword}}); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a request past the cap = %d, want 503", resp.StatusCode)
	}
	// The badge and the queue say so.
	if _, page := adminSession.get("/admin/requests"); !strings.Contains(page, "paused") {
		t.Error("the queue does not say requests are paused")
	}
	if _, err := h.store.UserByUsername(t.Context(), "second"); err == nil {
		t.Error("the cap let a second request in")
	}
	// Clearing the instance settings keeps the limits.
	if _, err := h.store.ClearSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	if limits, err := h.store.JoinLimits(t.Context()); err != nil || limits.Waiting != 1 {
		t.Errorf("clearing the settings lost the limits: %+v, %v", limits, err)
	}
}

func TestOwnersAreEmailedAboutRequests(t *testing.T) {
	h, admin := joinHarness(t, mailQueued)
	if _, err := h.store.DB().ExecContext(t.Context(), `UPDATE users SET email = 'boss@example.com', email_verified = 1 WHERE id = ?`, admin.ID); err != nil {
		t.Fatal(err)
	}
	// An unconfirmed administrator and a member get nothing.
	other, err := h.store.CreateUser(t.Context(), store.NewUser{Username: "deputy", Email: "deputy@example.com", PasswordHash: "x", Role: models.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	h.seedUser("cousin")
	h.askToJoin(t, "newcomer", "Hello there")
	h.srv.waitBackground()
	messages := h.mailer.sent()
	if len(messages) != 1 {
		t.Fatalf("sent %d messages, want 1 to the confirmed administrator", len(messages))
	}
	msg := messages[0]
	if msg.To != "boss@example.com" || !strings.Contains(msg.Body, "newcomer") || !strings.Contains(msg.Body, h.server.URL+"/admin/requests") {
		t.Fatalf("the owner email is wrong: %+v", msg)
	}
	// It went through the durable queue.
	var queued int
	if err := h.store.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM outbound_mail WHERE recipient = 'boss@example.com'`).Scan(&queued); err != nil || queued != 1 {
		t.Errorf("the owner email was not queued: %d, %v", queued, err)
	}
	if other.Email == "" {
		t.Fatal("the unconfirmed administrator has no address to leave out")
	}
}

func TestNoEmailWithoutMail(t *testing.T) {
	h, _ := joinHarness(t, mailOff)
	if _, resp, _ := h.askToJoin(t, "newcomer", ""); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("asking without mail configured = %d", resp.StatusCode)
	}
	if len(h.mailer.sent()) != 0 {
		t.Fatal("mail went out with no relay configured")
	}
}

func TestRequestsModeSendsRegistrationToJoin(t *testing.T) {
	h, _ := joinHarness(t, mailOff)
	guest := h.newSession(t)
	if resp, _ := guest.get("/register"); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/join" {
		t.Errorf("GET /register in requests mode = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := guest.post("/register", url.Values{"username": {"walkin"}, "password": {testPassword}}); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/join" {
		t.Errorf("POST /register without an invitation = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, err := h.store.UserByUsername(t.Context(), "walkin"); err == nil {
		t.Error("registration without an invitation made an account in requests mode")
	}
	// An empty invitation field is still no invitation.
	if resp, _ := guest.post("/register", url.Values{"username": {"walkin"}, "password": {testPassword}, "invite": {""}}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /register with an empty invitation = %d, want 403", resp.StatusCode)
	}
	if _, err := h.store.UserByUsername(t.Context(), "walkin"); err == nil {
		t.Error("an empty invitation made an account in requests mode")
	}
	resp, page := guest.get("/register?invite=")
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, `name="invite"`) || !strings.Contains(page, `href="/join"`) {
		t.Errorf("the invitation form in requests mode = %d", resp.StatusCode)
	}
	for _, path := range []string{"/", "/login"} {
		if _, page := guest.get(path); !strings.Contains(page, `href="/join"`) || !strings.Contains(page, `href="/register?invite="`) {
			t.Errorf("%s does not offer both ways in", path)
		}
	}

	// A valid invitation skips approval.
	code, _ := h.seedInvite(t, 1, nil)
	resp, _ = h.registerWith(url.Values{"username": {"invited"}, "invite": {code}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("an invitation in requests mode = %d", resp.StatusCode)
	}
	if u := h.pendingUser(t, "invited"); u.Pending || u.JoinedByRequest {
		t.Fatalf("an invited account waited for approval: %+v", u)
	}
	if n, err := h.srv.joinRequests.Count(t.Context()); err != nil || n != 0 {
		t.Fatalf("the invitation made a request: %d, %v", n, err)
	}
}

// Invitations from members who may invite skip approval in every mode but
// closed.
func TestMemberInvitationsSkipApprovalExceptWhenClosed(t *testing.T) {
	h, _, delegate, _ := delegatedInvitationHarness(t)
	_, body := delegate.post("/invites", url.Values{"max_uses": {"5"}})
	code := regexp.MustCompile(`value="(inv_[A-Za-z0-9_-]+)"`).FindStringSubmatch(body)
	if code == nil {
		t.Fatal("no invitation code")
	}
	for i, mode := range []join.Mode{join.ModeOpen, join.ModeRequests, join.ModeInviteOnly} {
		h.setPolicy(t, models.Settings{SignupMode: mode})
		name := "friend" + itoa64(int64(i))
		resp, _ := h.newSession(t).post("/register", url.Values{"username": {name}, "password": {testPassword}, "invite": {code[1]}})
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("a member's invitation in %s mode = %d", mode, resp.StatusCode)
		}
		if u := h.pendingUser(t, name); u.Pending {
			t.Fatalf("a member's invitation waited for approval in %s mode", mode)
		}
	}
	h.setPolicy(t, models.Settings{SignupMode: join.ModeClosed})
	if resp, _ := h.newSession(t).post("/register", url.Values{"username": {"latecomer"}, "password": {testPassword}, "invite": {code[1]}}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a member's invitation in closed mode = %d, want 403", resp.StatusCode)
	}
	if _, body := delegate.get("/invites"); !strings.Contains(body, "no invitation admits anybody") {
		t.Error("the invitations page does not warn that closed refuses invitations")
	}
}

func TestOnlyRequestsModeTakesRequests(t *testing.T) {
	for _, mode := range []join.Mode{join.ModeOpen, join.ModeInviteOnly, join.ModeClosed} {
		t.Run(string(mode), func(t *testing.T) {
			h, _ := joinHarness(t, mailOff)
			guest := h.newSession(t)
			_, form := guest.get("/join")
			token := joinCSRF(t, form)
			h.setPolicy(t, models.Settings{SignupMode: mode})
			if resp, page := guest.get("/join"); resp.StatusCode != http.StatusNotFound || strings.Contains(page, `name="username"`) {
				t.Errorf("the form in %s mode = %d", mode, resp.StatusCode)
			}
			resp, _ := guest.post("/join", url.Values{join.CSRFField: {token}, "username": {"sneaky"}, "password": {joinPassword}, "confirm": {joinPassword}})
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("a request in %s mode = %d, want 404", mode, resp.StatusCode)
			}
			if _, err := h.store.UserByUsername(t.Context(), "sneaky"); err == nil {
				t.Errorf("%s mode took a request", mode)
			}
			if _, page := guest.get("/"); strings.Contains(page, `href="/join"`) {
				t.Errorf("%s mode still links to the request form", mode)
			}
		})
	}
}

func TestJoinFormRefusesAdversarialInput(t *testing.T) {
	h, _ := joinHarness(t, mailOff)
	if err := h.store.SetJoinLimits(t.Context(), join.Limits{Waiting: 50, PerHour: 60}); err != nil {
		t.Fatal(err)
	}
	guest := h.newSession(t)
	_, form := guest.get("/join")
	token := joinCSRF(t, form)
	send := func(fields url.Values) *http.Response {
		fields.Set(join.CSRFField, token)
		resp, _ := guest.post("/join", fields)
		return resp
	}
	for name, fields := range map[string]url.Values{
		"oversized message": {"username": {"long1"}, "password": {joinPassword}, "confirm": {joinPassword}, "message": {strings.Repeat("x", 501)}},
		"bidi username":     {"username": {"ad\u202emin"}, "password": {joinPassword}, "confirm": {joinPassword}},
		"unicode username":  {"username": {"аdmin"}, "password": {joinPassword}, "confirm": {joinPassword}},
		"spaced username":   {"username": {"bo ss"}, "password": {joinPassword}, "confirm": {joinPassword}},
		"short password":    {"username": {"shorty"}, "password": {"elevenchars"}, "confirm": {"elevenchars"}},
		"long password":     {"username": {"longpw"}, "password": {strings.Repeat("p", 73)}, "confirm": {strings.Repeat("p", 73)}},
		"mismatch":          {"username": {"mismatch"}, "password": {joinPassword}, "confirm": {joinPassword + "x"}},
		"taken, other case": {"username": {"BOSS"}, "password": {joinPassword}, "confirm": {joinPassword}},
		"invalid utf-8":     {"username": {"utf8"}, "password": {joinPassword}, "confirm": {joinPassword}, "message": {"\xff\xfe"}},
		"oversized name":    {"username": {strings.Repeat("n", 33)}, "password": {joinPassword}, "confirm": {joinPassword}},
	} {
		if resp := send(fields); resp.StatusCode == http.StatusSeeOther {
			t.Errorf("%s was accepted", name)
		}
	}
	if n, err := h.srv.joinRequests.Count(t.Context()); err != nil || n != 0 {
		t.Fatalf("adversarial input made %d requests, %v", n, err)
	}
	// A spoofed role or invitation field is ignored: the account is a member.
	if resp := send(url.Values{"username": {"climber"}, "password": {joinPassword}, "confirm": {joinPassword},
		"role": {"admin"}, "can_invite": {"1"}, "message": {"a\u202eb\u2066c"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("an ordinary request with extra fields = %d", resp.StatusCode)
	}
	u := h.pendingUser(t, "climber")
	if u.Role != models.RoleMember || u.CanInvite {
		t.Fatalf("a spoofed field raised the account: %+v", u)
	}
	request, err := h.srv.joinRequests.Lookup(t.Context(), u.ID)
	if err != nil || request.Message != "abc" {
		t.Fatalf("bidirectional controls survived in the message: %q, %v", request.Message, err)
	}
	// A message of exactly 500 characters, multibyte, fits.
	if resp := send(url.Values{"username": {"wordy"}, "password": {joinPassword}, "confirm": {joinPassword}, "message": {strings.Repeat("é", 500)}}); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("a 500-character message = %d", resp.StatusCode)
	}
}

func TestPendingAccountsHaveNoWayIn(t *testing.T) {
	h, admin := joinHarness(t, mailDirect)
	h.askToJoin(t, "waiter", "")
	pending := h.pendingUser(t, "waiter")
	ctx := t.Context()

	if err := h.store.CreateSession(ctx, hashToken("tok"), pending.ID, time.Now().Add(time.Hour)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a session for a pending account: %v", err)
	}
	gen := apikeys.Generate()
	if _, err := h.store.CreateAPIKey(ctx, pending.ID, "k", gen.Prefix, gen.Hash, nil, apikeys.Scopes.All()); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("an API key for a pending account: %v", err)
	}
	if err := h.store.CreateAuthToken(ctx, pending.ID, store.TokenPasswordReset, "hash", time.Now().Add(time.Hour)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a token for a pending account: %v", err)
	}
	// A planted key still does not work.
	key := plantAPIKey(t, h.store, pending.ID)
	if resp, _ := h.apiDo(http.MethodGet, "/api/v1/me", key, nil, ""); resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		t.Errorf("a pending account's API key = %d", resp.StatusCode)
	}
	// No reset mail for a pending account.
	guest := h.newSession(t)
	guest.post("/forgot", url.Values{"identifier": {"waiter"}})
	if len(h.mailer.sent()) != 0 {
		t.Error("a pending account was sent a reset link")
	}
	// Administrators' account controls and the member pages do not know it.
	adminSession := h.sessionFor(t, admin.ID)
	if _, page := adminSession.get("/admin/users"); strings.Contains(page, "waiter") {
		t.Error("the admin user list shows a pending account")
	}
	for _, path := range []string{"/role", "/invites", "/disabled", "/reset", "/delete"} {
		adminSession.post("/admin/users/"+itoa64(pending.ID)+path, url.Values{"role": {"admin"}, "can_invite": {"1"}, "disabled": {"1"}})
	}
	if u := h.pendingUser(t, "waiter"); !u.Pending || u.Role != models.RoleMember || u.CanInvite || u.Disabled {
		t.Fatalf("an admin control changed a pending account: %+v", u)
	}
	if resp, _ := adminSession.get("/members/" + itoa64(pending.ID)); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a pending account's profile = %d, want 404", resp.StatusCode)
	}
	if _, page := h.newSession(t).get("/about"); strings.Contains(page, "waiter") {
		t.Error("the about page names a pending account")
	}
	if n, err := h.store.CountUsers(ctx); err != nil || n != 1 {
		t.Errorf("CountUsers = %d, %v; want only the administrator", n, err)
	}
}

func TestExpiredRequestsAreSweptByCleanup(t *testing.T) {
	h, _ := joinHarness(t, mailOff)
	h.askToJoin(t, "slowpoke", "")
	h.srv.joinOffset.Add(int64(join.Lifetime))
	h.srv.runCleanup(t.Context())
	if _, err := h.store.UserByUsername(t.Context(), "slowpoke"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an expired request survived cleanup: %v", err)
	}
}

func TestSignupModeRadiosInSettings(t *testing.T) {
	h, admin := joinHarness(t, mailOff)
	s := h.sessionFor(t, admin.ID)
	_, page := s.get("/admin/settings")
	for _, mode := range join.Modes() {
		if !strings.Contains(page, `name="signup_mode" value="`+string(mode)+`"`) {
			t.Errorf("no radio for %s", mode)
		}
	}
	if !strings.Contains(page, `name="signup_mode" value="requests" checked`) {
		t.Error("the current mode is not checked")
	}
	for _, bad := range [][]string{{"wide-open"}, {"open", "closed"}, {""}, {"open\x00"}, {"invite_only"}} {
		before := h.srv.policy().SignupMode
		resp, _ := s.post("/admin/settings", url.Values{"signup_mode": bad, "anonymous_ttl": {"1h"}, "default_visibility": {"members"}})
		if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "error=") || h.srv.policy().SignupMode != before {
			t.Errorf("signup_mode %q was not refused", bad)
		}
	}
	for _, mode := range join.Modes() {
		s.post("/admin/settings", url.Values{"signup_mode": {string(mode)}, "anonymous_ttl": {"1h"}, "default_visibility": {"members"}})
		if h.srv.policy().SignupMode != mode {
			t.Errorf("saving %s gave %s", mode, h.srv.policy().SignupMode)
		}
	}
	for profile, want := range map[string]join.Mode{"personal": join.ModeClosed, "group": join.ModeInviteOnly, "public": join.ModeOpen} {
		s.post("/admin/settings", url.Values{"profile": {profile}})
		if got := h.srv.policy().SignupMode; got != want {
			t.Errorf("profile %s gave %s, want %s", profile, got, want)
		}
	}
}

func TestOIDCInRequestsModeMakesALinkedPendingAccount(t *testing.T) {
	idp := newFakeIDP(t)
	h := oidcHarness(t, idp)
	admin := h.provisionAdmin("boss")
	h.setPolicy(t, models.Settings{SignupMode: join.ModeRequests})
	idp.setIdentity("subject-asker", "asker@example.com", true, "asker")

	client := h.newSession(t)
	resp := h.callback(t, idp, client.client, h.authorize(t, client.client, ""))
	if !strings.HasSuffix(resp.Header.Get("Location"), "/auth/oidc/complete") {
		t.Fatalf("an unknown identity went to %q", resp.Header.Get("Location"))
	}
	_, page := client.get("/auth/oidc/complete")
	if !strings.Contains(page, `name="message"`) || !strings.Contains(page, "ask to join") {
		t.Fatalf("the completion page does not offer a request: %s", truncate(page))
	}
	resp, _ = client.post("/auth/oidc/complete", url.Values{"username": {"asker"}, "message": {"Through the provider"}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/join/waiting" {
		t.Fatalf("completing without a code = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	pending := h.pendingUser(t, "asker")
	var passwordSet int
	if err := h.store.DB().QueryRowContext(t.Context(), `SELECT password_set FROM users WHERE id = ?`, pending.ID).Scan(&passwordSet); err != nil {
		t.Fatal(err)
	}
	if !pending.Pending || pending.Email != "" || passwordSet != 0 {
		t.Fatalf("the provider request is not a pending, password-less account: %+v, password_set %d", pending, passwordSet)
	}
	identity, err := h.store.IdentityBySubject(t.Context(), idp.server.URL, "subject-asker")
	if err != nil || identity.UserID != pending.ID {
		t.Fatalf("the identity is not linked to the request: %+v, %v", identity, err)
	}
	if client.signedIn() {
		t.Fatal("the provider request got a member session")
	}

	// Signing in again with the provider shows the waiting page.
	again := h.newSession(t)
	resp = h.callback(t, idp, again.client, h.authorize(t, again.client, ""))
	if resp.Header.Get("Location") != "/join/waiting" || again.signedIn() {
		t.Fatalf("a pending provider sign-in went to %q", resp.Header.Get("Location"))
	}

	// Approved, the same sign-in makes a member session.
	request, err := h.srv.joinRequests.Lookup(t.Context(), pending.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.srv.joinRequests.Approve(t.Context(), request.Key(), admin.ID); err != nil {
		t.Fatal(err)
	}
	member := h.newSession(t)
	h.callback(t, idp, member.client, h.authorize(t, member.client, ""))
	if !member.signedIn() {
		t.Fatal("the approved provider account cannot sign in")
	}
}

func TestOIDCInClosedModeRefusesNewAccounts(t *testing.T) {
	idp := newFakeIDP(t)
	h := oidcHarness(t, idp)
	h.provisionAdmin("boss")
	h.setPolicy(t, models.Settings{SignupMode: join.ModeClosed})
	code, _ := h.seedInvite(t, 1, nil)
	idp.setIdentity("subject-late", "late@example.com", true, "late")
	client := h.newSession(t)
	h.callback(t, idp, client.client, h.authorize(t, client.client, ""))
	if _, page := client.get("/auth/oidc/complete"); !strings.Contains(page, "not even with an invitation") || strings.Contains(page, `name="username"`) {
		t.Errorf("the closed completion page offers a form: %s", truncate(page))
	}
	if resp, _ := client.post("/auth/oidc/complete", url.Values{"username": {"late"}, "invite": {code}}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("completing with an invitation in closed mode = %d, want 403", resp.StatusCode)
	}
	if _, err := h.store.UserByUsername(t.Context(), "late"); err == nil {
		t.Fatal("closed mode made an account through the provider")
	}
}

// The join pages are mounted under one prefix rather than per route, so the
// route table test does not see them; each is checked here.
func TestJoinRoutesExist(t *testing.T) {
	h, _ := joinHarness(t, mailOff)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/join", http.StatusOK},
		{"HEAD", "/join", http.StatusOK},
		{"GET", "/join/waiting", http.StatusSeeOther},
		{"POST", "/join/withdraw", http.StatusSeeOther},
		{"POST", "/join/leave", http.StatusSeeOther},
		{"DELETE", "/join", http.StatusMethodNotAllowed},
		{"GET", "/join/withdraw", http.StatusMethodNotAllowed},
		{"POST", "/join/waiting", http.StatusMethodNotAllowed},
		{"GET", "/join/nonsense", http.StatusNotFound},
	} {
		req, err := http.NewRequest(tc.method, h.server.URL+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := h.newSession(t).client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		mustClose(t, resp.Body)
		if resp.StatusCode != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.want)
		}
	}
	// A signed-in member has nothing to ask for.
	if resp, _ := h.get("/join"); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/recent" {
		t.Errorf("a member on /join = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}
