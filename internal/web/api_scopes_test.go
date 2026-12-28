// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/airencracken/comfylib/apiscope"
	"github.com/airencracken/comfylib/apiscope/apiscopetest"

	"imvault/internal/apikeys"
	"imvault/internal/store"
)

// seedScopedKey mints a key holding the named scopes and returns the secret.
func (h *harness) seedScopedKey(userID int64, names ...string) string {
	h.t.Helper()
	gen := apikeys.Generate()
	if _, err := h.store.CreateAPIKey(h.t.Context(), userID, "scoped", gen.Prefix, gen.Hash, nil, apikeys.Scopes.MustGrant(names...)); err != nil {
		h.t.Fatalf("seed scoped key: %v", err)
	}
	return gen.Full
}

// scopeProbe sends requests through the real server with real keys, one per
// grant, minted on first use. Imvault cannot hold a key with no scopes, so
// that grant is reported as unrepresentable.
type scopeProbe struct {
	h    *harness
	user int64
	mu   sync.Mutex
	keys map[string]string
}

func newScopeProbe(h *harness, user int64) *scopeProbe {
	return &scopeProbe{h: h, user: user, keys: map[string]string{}}
}

func (p *scopeProbe) key(grant apiscope.Grant) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if key, ok := p.keys[grant.String()]; ok {
		return key
	}
	key := p.h.seedScopedKey(p.user, grant.Names()...)
	p.keys[grant.String()] = key
	return key
}

func (p *scopeProbe) do(_ testing.TB, method, path string, grant apiscope.Grant) *http.Response {
	key := ""
	if grant.Valid() {
		if grant.Empty() {
			return nil
		}
		key = p.key(grant)
	}
	resp, body := p.h.apiDo(method, path, key, nil, "")
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp
}

func registeredPatterns(t *testing.T) []string {
	t.Helper()
	var patterns []string
	for _, route := range registeredRoutes(t) {
		patterns = append(patterns, route[0]+" "+route[1])
	}
	return patterns
}

// Every API route names a scope, and the real middleware enforces exactly
// that scope: no key gets 401, a key holding every other scope gets 403
// insufficient_scope naming it, and a key holding only it gets through.
func TestEveryAPIRouteDeclaresAScope(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("scoped")
	apiscopetest.Declared(t, h.srv.api, registeredPatterns(t))
	apiscopetest.Coverage(t, h.srv.api, newScopeProbe(h, owner.ID).do)
}

// The scope of each route is the one the API documents. A change here is a
// change to what existing keys may do, so it has to be deliberate.
func TestAPIRouteScopes(t *testing.T) {
	h := newHarness(t)
	want := map[string]string{
		"GET /api/v1/me": "read", "GET /api/v1/on-this-day": "read", "GET /api/v1/moments": "read",
		"POST /api/v1/upload": "upload",
		"GET /api/v1/files":   "read", "GET /api/v1/files/{id}": "read",
		"PATCH /api/v1/files/{id}": "write", "DELETE /api/v1/files/{id}": "write",
		"POST /api/v1/files/{id}/tags": "write", "POST /api/v1/files/tags": "write",
		"POST /api/v1/library/{action}": "write", "GET /api/v1/trash": "read",
		"POST /api/v1/trash/{id}/restore": "write", "DELETE /api/v1/trash/{id}": "write",
		"DELETE /api/v1/files/{id}/tags/{tagRef}": "write",
		"GET /api/v1/albums":                      "read", "POST /api/v1/albums": "write",
		"GET /api/v1/albums/{ref}": "read", "GET /api/v1/albums/{ref}/preview": "read",
		"GET /api/v1/albums/{ref}/collage": "read",
		"PATCH /api/v1/albums/{ref}":       "write", "DELETE /api/v1/albums/{ref}": "write",
		"POST /api/v1/albums/{ref}/files": "write", "DELETE /api/v1/albums/{ref}/files/{fileID}": "write",
		"GET /api/v1/tags": "read", "GET /api/v1/search": "read",
		"GET /api/v1/shared": "read",
	}
	got := map[string]string{}
	for _, route := range h.srv.api.Routes() {
		got[route.Pattern()] = route.Scope
	}
	for pattern, scope := range want {
		if got[pattern] != scope {
			t.Errorf("%s needs %q, want %q", pattern, got[pattern], scope)
		}
	}
	for pattern := range got {
		if _, ok := want[pattern]; !ok {
			t.Errorf("%s is new; add it to this table with its scope", pattern)
		}
	}
}

// A read-only key is refused on every route that is not a GET, with 403 and
// a plain explanation, before the handler runs: the data is untouched.
func TestReadOnlyKeyIsRefusedOnEveryNonGETRoute(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("reader")
	full := h.seedKey(owner.ID, "full", nil)
	id := h.uploadOne(full, "keep.png", 8, 8)
	read := h.seedScopedKey(owner.ID, apikeys.ScopeRead)

	refused := 0
	for _, route := range h.srv.api.Routes() {
		if route.Method == http.MethodGet {
			continue
		}
		path := strings.ReplaceAll(apiscopetest.Path(route), apiscopetest.ProbeValue, id)
		resp, body := h.apiDo(route.Method, path, read, strings.NewReader(`{"title":"x","files":["`+id+`"]}`), "application/json")
		challenge := resp.Header.Get("WWW-Authenticate")
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(challenge, `error="insufficient_scope"`) {
			t.Errorf("%s %s with a read-only key: %d %q", route.Method, path, resp.StatusCode, challenge)
			continue
		}
		var envelope map[string]string
		if err := json.Unmarshal(body, &envelope); err != nil || !strings.Contains(envelope["error"], "permission") {
			t.Errorf("%s %s: body %s is not a plain JSON explanation", route.Method, path, body)
		}
		refused++
	}
	if refused < 14 {
		t.Fatalf("only %d non-GET routes were checked", refused)
	}
	if _, err := h.store.FileByID(t.Context(), id); err != nil {
		t.Fatalf("a refused request changed the file: %v", err)
	}
	if resp, _ := h.apiDo(http.MethodGet, "/api/v1/files/"+id, read, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("the read-only key cannot read: %d", resp.StatusCode)
	}
}

// Property: for every combination of scopes a key can hold and every API
// route, the scope check lets the request through exactly when the key holds
// the route's scope.
func TestPropertyAccessMatchesHeldScopes(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("property")
	probe := newScopeProbe(h, owner.ID)
	names := []string{apikeys.ScopeRead, apikeys.ScopeUpload, apikeys.ScopeWrite}
	for mask := 1; mask < 1<<len(names); mask++ {
		var held []string
		for i, name := range names {
			if mask&(1<<i) != 0 {
				held = append(held, name)
			}
		}
		grant := apikeys.Scopes.MustGrant(held...)
		for _, route := range h.srv.api.Routes() {
			resp := probe.do(t, route.Method, apiscopetest.Path(route), grant)
			mustClose(t, resp.Body)
			insufficient := resp.StatusCode == http.StatusForbidden && strings.Contains(resp.Header.Get("WWW-Authenticate"), "insufficient_scope")
			if resp.StatusCode == http.StatusUnauthorized || insufficient == grant.Has(route.Scope) {
				t.Errorf("key %q on %s: %d", grant, route.Pattern(), resp.StatusCode)
			}
		}
	}
}

// An upload-only key uploads, and that is all: it cannot list files and it
// does not authenticate a download of the private file it just uploaded.
func TestUploadOnlyKeyCanOnlyUpload(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("uploader")
	key := h.seedScopedKey(owner.ID, apikeys.ScopeUpload)
	resp, raw := h.apiUpload(key, map[string]string{"visibility": "private"}, map[string][]byte{"shot.png": pngFixture(t, 8, 8)})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload-only key could not upload: %d %s", resp.StatusCode, truncate(string(raw)))
	}
	id := decodeUpload(t, raw).Files[0].ID
	if resp, _ := h.apiDo(http.MethodGet, "/api/v1/files", key, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Errorf("upload-only key listed files: %d", resp.StatusCode)
	}
	for _, kind := range []string{"raw", "thumb", "preview"} {
		if resp, _ := h.apiDo(http.MethodGet, "/f/"+id+"/"+kind, key, nil, ""); resp.StatusCode == http.StatusOK {
			t.Errorf("upload-only key downloaded the private %s", kind)
		}
	}
	read := h.seedScopedKey(owner.ID, apikeys.ScopeRead)
	if resp, _ := h.apiDo(http.MethodGet, "/f/"+id+"/thumb", read, nil, ""); resp.StatusCode != http.StatusOK {
		t.Errorf("read key could not fetch its own private thumbnail: %d", resp.StatusCode)
	}
}

// A read key fetches its owner's private thumbnails, and what it gets is the
// re-encoded thumbnail with nothing of the photo's location in it.
func TestReadKeyThumbnailsCarryNoMetadata(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("thumbs")
	full := h.seedKey(owner.ID, "full", nil)
	resp, raw := h.apiUpload(full, map[string]string{"visibility": "private", "metadata": "shown", "location": "shown"},
		map[string][]byte{"phone.jpg": jpegWithLocation(t)})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d %s", resp.StatusCode, truncate(string(raw)))
	}
	file := decodeUpload(t, raw).Files[0]
	read := h.seedScopedKey(owner.ID, apikeys.ScopeRead)
	thumb, err := url.Parse(file.ThumbURL)
	if err != nil {
		t.Fatal(err)
	}
	resp, body := h.apiDo(http.MethodGet, thumb.RequestURI(), read, nil, "")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/") {
		t.Fatalf("thumbnail with a read key: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if bytes.Contains(body, []byte(gpsMarker)) || bytes.Contains(body, []byte("Exif\x00")) {
		t.Fatal("the thumbnail carries the photo's metadata")
	}
	if resp, _ := h.apiDo(http.MethodGet, thumb.RequestURI(), "", nil, ""); resp.StatusCode == http.StatusOK {
		t.Fatal("the private thumbnail was served without a key")
	}
}

func TestMeReportsTheKeysScopes(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("whoami")
	for _, tc := range []struct {
		held []string
		want string
	}{
		{[]string{"read"}, `["read"]`},
		{[]string{"write", "read"}, `["read","write"]`},
		{[]string{"upload", "read", "write"}, `["read","upload","write"]`},
	} {
		resp, body := h.apiDo(http.MethodGet, "/api/v1/me", h.seedScopedKey(owner.ID, tc.held...), nil, "")
		var me map[string]json.RawMessage
		if err := json.Unmarshal(body, &me); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("me: %d %s", resp.StatusCode, body)
		}
		compact := new(bytes.Buffer)
		if err := json.Compact(compact, me["scopes"]); err != nil || compact.String() != tc.want {
			t.Errorf("held %v: scopes %s, want %s", tc.held, me["scopes"], tc.want)
		}
		var keys []string
		for k := range me {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if got := strings.Join(keys, ","); got != "admin,can_moderate,created,email,id,role,scopes,username" {
			t.Errorf("me fields changed: %s", got)
		}
	}
	// Keys issued before scopes existed report all three.
	resp, body := h.apiDo(http.MethodGet, "/api/v1/me", h.seedKey(owner.ID, "old", nil), nil, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"scopes": [`)) || !bytes.Contains(body, []byte(`"upload"`)) {
		t.Fatalf("full key: %d %s", resp.StatusCode, body)
	}
}

// A stored scope list this release cannot read makes the key invalid rather
// than guessing what it may do.
func TestUnreadableStoredScopesFailClosed(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("future")
	key := h.seedScopedKey(owner.ID, apikeys.ScopeRead)
	prefix, _ := apikeys.Split(key)
	for _, stored := range []string{"read admin", "everything", "read_all"} {
		if _, err := h.store.DB().ExecContext(t.Context(), `UPDATE api_keys SET scopes = ? WHERE prefix = ?`, stored, prefix); err != nil {
			t.Fatal(err)
		}
		resp, _ := h.apiDo(http.MethodGet, "/api/v1/me", key, nil, "")
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "invalid_token") {
			t.Errorf("stored %q: %d %q", stored, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
	}
}

func TestCreateAPIKeyRefusesEmptyOrForeignScopes(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("refused")
	other := apiscope.MustDeclare(apiscope.Scope{Name: "read", Label: "Read", Description: "Another app."})
	for name, grant := range map[string]apiscope.Grant{"zero": {}, "none": apikeys.Scopes.None(), "foreign": other.All()} {
		gen := apikeys.Generate()
		if _, err := h.store.CreateAPIKey(t.Context(), owner.ID, name, gen.Prefix, gen.Hash, nil, grant); err != store.ErrInvalidScopes {
			t.Errorf("%s: %v", name, err)
		}
	}
	if keys, _ := h.store.APIKeysByUser(t.Context(), owner.ID); len(keys) != 0 {
		t.Fatalf("%d refused keys were stored", len(keys))
	}
}

// Forged, malformed and ambiguous credentials never authenticate, and the
// header shapes clients already use keep working.
func TestAPIKeyHeaderShapes(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("headers")
	key := h.seedScopedKey(owner.ID, apikeys.ScopeRead)
	forged := key[:len(key)-1] + map[bool]string{true: "a", false: "b"}[key[len(key)-1] != 'a']
	other := h.seedScopedKey(owner.ID, apikeys.ScopeRead)
	cases := []struct {
		name    string
		headers map[string][]string
		status  int
		code    string
	}{
		{"bearer", map[string][]string{"Authorization": {"Bearer " + key}}, 200, ""},
		{"lowercase scheme", map[string][]string{"Authorization": {"bearer " + key}}, 200, ""},
		{"x-api-key", map[string][]string{"X-Api-Key": {key}}, 200, ""},
		{"proxy basic auth and x-api-key", map[string][]string{"Authorization": {"Basic dXNlcjpwYXNz"}, "X-Api-Key": {key}}, 200, ""},
		{"nothing", nil, 401, ""},
		{"forged secret", map[string][]string{"Authorization": {"Bearer " + forged}}, 401, "invalid_token"},
		{"wrong scheme prefix", map[string][]string{"Authorization": {"Bearer wit" + key[3:]}}, 401, "invalid_token"},
		{"truncated", map[string][]string{"Authorization": {"Bearer " + key[:20]}}, 401, "invalid_token"},
		{"both headers", map[string][]string{"Authorization": {"Bearer " + key}, "X-Api-Key": {key}}, 401, "invalid_token"},
		{"two keys", map[string][]string{"Authorization": {"Bearer " + key, "Bearer " + other}}, 401, "invalid_token"},
		{"quoted", map[string][]string{"Authorization": {`Bearer "` + key + `"`}}, 401, "invalid_token"},
		{"huge", map[string][]string{"Authorization": {"Bearer imv_" + strings.Repeat("a", 8000)}}, 401, "invalid_token"},
		{"sql", map[string][]string{"X-Api-Key": {"imv_' OR 1=1 --_x"}}, 401, "invalid_token"},
	}
	for _, tc := range cases {
		req, err := http.NewRequest(http.MethodGet, h.server.URL+"/api/v1/me", nil)
		if err != nil {
			t.Fatal(err)
		}
		for name, values := range tc.headers {
			req.Header[name] = values
		}
		resp, err := (&http.Client{Transport: h.client.Transport}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readAll(t, resp.Body)
		mustClose(t, resp.Body)
		challenge := resp.Header.Get("WWW-Authenticate")
		if resp.StatusCode != tc.status || (tc.code != "" && !strings.Contains(challenge, tc.code)) {
			t.Errorf("%s: %d %q", tc.name, resp.StatusCode, challenge)
		}
		if strings.Contains(body, key) || strings.Contains(body, forged) {
			t.Errorf("%s: the response echoed the key", tc.name)
		}
	}
}

// Concurrent creations each store their own scopes and nothing else.
func TestConcurrentKeyCreationKeepsEachKeysScopes(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("parallel")
	grants := []apiscope.Grant{
		apikeys.Scopes.MustGrant("read"), apikeys.Scopes.MustGrant("upload"),
		apikeys.Scopes.MustGrant("write", "read"), apikeys.Scopes.All(),
	}
	var wg sync.WaitGroup
	want := make([]string, 32)
	prefixes := make([]string, 32)
	for i := range want {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			gen := apikeys.Generate()
			grant := grants[i%len(grants)]
			if _, err := h.store.CreateAPIKey(t.Context(), owner.ID, "k", gen.Prefix, gen.Hash, nil, grant); err != nil {
				t.Error(err)
				return
			}
			want[i], prefixes[i] = grant.String(), gen.Prefix
		}(i)
	}
	wg.Wait()
	for i, prefix := range prefixes {
		key, err := h.store.APIKeyByPrefix(t.Context(), prefix)
		if err != nil || key.Scopes != want[i] {
			t.Fatalf("key %d stored %q, want %q (%v)", i, key.Scopes, want[i], err)
		}
	}
	// A repeated prefix is refused as a whole: the first key keeps its scopes.
	gen := apikeys.Generate()
	if _, err := h.store.CreateAPIKey(t.Context(), owner.ID, "a", gen.Prefix, gen.Hash, nil, grants[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.CreateAPIKey(t.Context(), owner.ID, "b", gen.Prefix, "other", nil, apikeys.Scopes.All()); err == nil {
		t.Fatal("a duplicate prefix was stored")
	}
	if key, _ := h.store.APIKeyByPrefix(t.Context(), gen.Prefix); key.Scopes != "read" || key.Name != "a" {
		t.Fatalf("the duplicate changed the first key: %+v", key)
	}
}

// The keys page offers every scope with Comfylib's wording, stores exactly
// what was ticked, shows it, and refuses an empty or unknown choice.
func TestKeysPageCreatesScopedKeys(t *testing.T) {
	h := newHarness(t)
	h.get("/")
	h.postForm("/register", url.Values{"csrf_token": {h.csrf()}, "username": {"alice"}, "password": {"hunter2hunter2"}})
	user, err := h.store.UserByUsername(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	_, page := h.get("/settings/api-keys")
	for _, scope := range apikeys.Scopes.Scopes() {
		if !strings.Contains(page, `name="scopes" value="`+scope.Name+`"`) || !strings.Contains(page, scope.Description) {
			t.Errorf("the form does not offer %q with its description", scope.Name)
		}
	}

	for _, tc := range []struct {
		scopes []string
		error  string
	}{
		{nil, "Choose at least one permission"},
		{[]string{"read", "admin"}, "permission doesn&#39;t exist"},
		{[]string{"Read"}, "permission doesn&#39;t exist"},
		{[]string{""}, "permission doesn&#39;t exist"},
	} {
		_, panel := h.postForm("/settings/api-keys", url.Values{"csrf_token": {h.csrf()}, "name": {"bad"}, "scopes": tc.scopes, "current_password": {"hunter2hunter2"}})
		if !strings.Contains(panel, tc.error) || extractKey(panel) != "" {
			t.Errorf("%v: %s", tc.scopes, truncate(panel))
		}
		if strings.Contains(panel, "read") && len(tc.scopes) > 0 && tc.scopes[0] == "read" && !strings.Contains(panel, `value="read" checked`) {
			t.Errorf("%v: the ticked permissions were lost", tc.scopes)
		}
	}
	if keys, _ := h.store.APIKeysByUser(t.Context(), user.ID); len(keys) != 0 {
		t.Fatalf("a refused form stored %d keys", len(keys))
	}

	// Without the CSRF token, in the form or the header, nothing is created.
	form := url.Values{"name": {"forged"}, "scopes": {"read", "upload", "write"}, "current_password": {"hunter2hunter2"}}
	req, err := http.NewRequest(http.MethodPost, h.server.URL+"/settings/api-keys", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, resp.Body)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("a form without its CSRF token answered %d", resp.StatusCode)
	}
	if keys, _ := h.store.APIKeysByUser(t.Context(), user.ID); len(keys) != 0 {
		t.Fatal("a forged form created a key")
	}

	_, panel := h.postForm("/settings/api-keys", url.Values{"csrf_token": {h.csrf()}, "name": {"dashboard"}, "scopes": {"read", "read"}, "current_password": {"hunter2hunter2"}})
	secret := extractKey(panel)
	if secret == "" {
		t.Fatalf("no key revealed: %s", truncate(panel))
	}
	keys, err := h.store.APIKeysByUser(t.Context(), user.ID)
	if err != nil || len(keys) != 1 || keys[0].Scopes != "read" {
		t.Fatalf("stored %+v (%v)", keys, err)
	}
	if !strings.Contains(panel, "<td>Read</td>") {
		t.Errorf("the key list does not show the permission: %s", truncate(panel))
	}
	if resp, _ := h.apiDo(http.MethodDelete, "/api/v1/albums/x", secret, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Errorf("the read-only key from the form could write: %d", resp.StatusCode)
	}
}
