package web

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"imvault/internal/store"
)

func TestUploadReviewOnlyReportsTheOwnersActiveFiles(t *testing.T) {
	h := newLibraryHarness(t, nil)
	alice, bob := h.seedUser("alice"), h.seedUser("bob")
	data := pngFixture(t, 12, 17)
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	key := h.seedKey(alice.ID, "upload", nil)
	resp, raw := h.apiUpload(key, map[string]string{"visibility": "private"}, map[string][]byte{"photo.png": data})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("fixture upload failed: %d %s", resp.StatusCode, raw)
	}
	for _, tc := range []struct {
		user       int64
		duplicates []string
	}{{alice.ID, []string{hash}}, {bob.ID, nil}} {
		client := h.signIn(t, tc.user)
		params := url.Values{"csrf_token": {h.csrfFor(t, client)}, "sha256": {hash}}
		result, err := client.PostForm(h.server.URL+"/upload/review", params)
		if err != nil {
			t.Fatal(err)
		}
		var body struct{ Duplicates []string }
		err = json.NewDecoder(result.Body).Decode(&body)
		result.Body.Close()
		if err != nil || result.StatusCode != http.StatusOK || result.Header.Get("Cache-Control") != "no-store" ||
			!slices.Equal(body.Duplicates, tc.duplicates) {
			t.Fatalf("unexpected duplicate result: %d %+v %v", result.StatusCode, body, err)
		}
		params["sha256"] = []string{strings.Repeat("x", 64)}
		if got := doForm(t, client, h.server.URL, "/upload/review", params); got.StatusCode != http.StatusBadRequest {
			t.Fatal("invalid fingerprint accepted", got.StatusCode)
		}
		params["sha256"], params["csrf_token"] = []string{hash}, []string{"forged"}
		if got := doForm(t, client, h.server.URL, "/upload/review", params); got.StatusCode != http.StatusForbidden {
			t.Fatal("review bypassed CSRF protection", got.StatusCode)
		}
	}
	if count, err := h.store.CountFiles(t.Context(), store.FileQuery{OwnerID: &alice.ID}); count != 1 || err != nil {
		t.Fatal("review changed upload records", count, err)
	}
	id, err := h.store.ActiveUploadByHash(t.Context(), alice.ID, hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.TrashFile(t.Context(), id, alice.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	client := h.signIn(t, alice.ID)
	params := url.Values{"csrf_token": {h.csrfFor(t, client)}, "sha256": {hash}}
	result := doForm(t, client, h.server.URL, "/upload/review", params)
	var body struct{ Duplicates []string }
	err = json.NewDecoder(result.Body).Decode(&body)
	result.Body.Close()
	if err != nil || result.StatusCode != http.StatusOK || len(body.Duplicates) != 0 {
		t.Fatal("review reported a file from Trash", result.StatusCode, body.Duplicates, err)
	}
}
