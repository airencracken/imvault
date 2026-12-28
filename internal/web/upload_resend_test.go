// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/quick"
	"time"

	"imvault/internal/models"
)

// sendKeyed uploads files with the keys the upload page would give them.
func (h *harness) sendKeyed(keys []string, files []uploadFile, extra ...string) (int, string) {
	h.t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	write := func(name, value string) {
		if err := form.WriteField(name, value); err != nil {
			h.t.Fatal(err)
		}
	}
	write("csrf_token", h.csrf())
	for i := 0; i+1 < len(extra); i += 2 {
		write(extra[i], extra[i+1])
	}
	for _, key := range keys {
		write("upload_key", key)
	}
	for _, file := range files {
		part, err := form.CreateFormFile("files", file.name)
		if err == nil {
			_, err = part.Write(file.data)
		}
		if err != nil {
			h.t.Fatal(err)
		}
	}
	if err := form.Close(); err != nil {
		h.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, h.server.URL+"/upload", &body)
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("HX-Request", "true")
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Error(err)
		return 0, ""
	}
	defer mustClose(h.t, resp.Body)
	text, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(text)
}

func uploadKey(n int) string { return fmt.Sprintf("%032x", n) }

func (h *harness) savedFiles() int {
	h.t.Helper()
	var n int
	if err := h.store.DB().QueryRow(`SELECT count(*) FROM files WHERE trashed_at IS NULL`).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func TestResentUploadIsNotSavedTwice(t *testing.T) {
	h := newHarness(t)
	h.registerForm("marcus")
	files := []uploadFile{{name: "a.png", data: pngFixture(t, 40, 30)}, {name: "b.png", data: pngFixture(t, 41, 30)}}
	keys := []string{uploadKey(1), uploadKey(2)}

	// The first try got through one file before it was cut off.
	if status, _ := h.sendKeyed(keys[:1], files[:1]); status != http.StatusOK {
		t.Fatal(status)
	}
	for range 2 {
		status, body := h.sendKeyed(keys, files)
		if status != http.StatusOK || !strings.Contains(body, `data-saved="2"`) {
			t.Fatalf("a resend must answer as the first try did: %d %s", status, truncate(body))
		}
	}
	if n := h.savedFiles(); n != 2 {
		t.Fatalf("%d files saved, want 2", n)
	}

	// A second copy on purpose, and a key reused for other content, are new.
	h.sendKeyed([]string{uploadKey(3)}, files[:1])
	h.sendKeyed(keys[:1], files[1:])
	h.sendKeyed(nil, files[:1])
	if n := h.savedFiles(); n != 5 {
		t.Fatalf("%d files saved, want 5", n)
	}
}

// Sending again with a tighter audience must never answer with the wider copy.
func TestResendFollowsAChangedAudience(t *testing.T) {
	h := newHarness(t)
	h.registerForm("marcus")
	file := []uploadFile{{name: "a.png", data: pngFixture(t, 40, 30)}}
	keys := []string{uploadKey(1)}
	h.sendKeyed(keys, file, "visibility", "public", "share_location", "1")
	for _, extra := range [][]string{{"visibility", "private"}, {"visibility", "private"}} {
		_, body := h.sendKeyed(keys, file, extra...)
		saved, err := h.store.FileByID(t.Context(), firstFileID(t, body))
		if err != nil || saved.Visibility != models.VisibilityPrivate {
			t.Fatalf("%v answered with a %s file: %v", extra, saved.Visibility, err)
		}
	}
	if n := h.savedFiles(); n != 2 {
		t.Fatalf("%d files saved, want 2", n)
	}
}

func TestResendsAtTheSameTimeSaveOnce(t *testing.T) {
	h := newHarness(t)
	h.registerForm("marcus")
	h.csrf()
	file := []uploadFile{{name: "a.png", data: pngFixture(t, 40, 30)}}
	var wait sync.WaitGroup
	for range 6 {
		wait.Go(func() { h.sendKeyed([]string{uploadKey(9)}, file) })
	}
	wait.Wait()
	if n := h.savedFiles(); n != 1 {
		t.Fatalf("%d files saved, want 1", n)
	}
}

func TestResendAfterDeletingSavesAgain(t *testing.T) {
	h := newHarness(t)
	h.registerForm("marcus")
	file := []uploadFile{{name: "a.png", data: pngFixture(t, 40, 30)}}
	h.sendKeyed([]string{uploadKey(1)}, file)
	if _, err := h.store.DB().Exec(`UPDATE files SET trashed_at=1`); err != nil {
		t.Fatal(err)
	}
	h.sendKeyed([]string{uploadKey(1)}, file)
	if n := h.savedFiles(); n != 1 {
		t.Fatalf("%d files saved, want 1", n)
	}
}

func TestMalformedUploadKeysAreRefused(t *testing.T) {
	h := newHarness(t)
	h.registerForm("marcus")
	files := []uploadFile{{name: "a.png", data: pngFixture(t, 40, 30)}, {name: "b.png", data: pngFixture(t, 41, 30)}}
	for _, keys := range [][]string{
		{uploadKey(1)}, {uploadKey(1), uploadKey(2), uploadKey(3)}, {uploadKey(1), ""},
		{uploadKey(1), strings.Repeat("G", 32)}, {uploadKey(1), uploadKey(2) + "\n"}, {uploadKey(1), "' OR 1=1--"},
	} {
		if status, _ := h.sendKeyed(keys, files); status != http.StatusBadRequest {
			t.Errorf("%q: %d", keys, status)
		}
	}
	if n := h.savedFiles(); n != 0 {
		t.Fatalf("%d files saved", n)
	}
}

func TestSavedUploadsStayBoundedAndPersonal(t *testing.T) {
	var u savedUploads
	start := time.Now()
	for i := range maxResends + 50 {
		u.add(resendKey{1, uploadKey(i)}, savedUpload{sha: "s", file: "f", at: start})
	}
	if len(u.saved) != maxResends || len(u.order) != maxResends {
		t.Fatalf("%d keys, %d in order", len(u.saved), len(u.order))
	}
	last := resendKey{1, uploadKey(maxResends)}
	if _, ok := u.find(last, "s", uploadOptions{}, start); !ok {
		t.Error("a recent key was forgotten")
	}
	for name, try := range map[string]struct {
		key resendKey
		sha string
		at  time.Time
	}{"another member": {resendKey{2, last.key}, "s", start}, "other content": {last, "x", start}, "too late": {last, "s", start.Add(resendTTL + time.Second)}} {
		if _, ok := u.find(try.key, try.sha, uploadOptions{}, try.at); ok {
			t.Errorf("%s: matched", name)
		}
	}
	u.add(resendKey{1, "new"}, savedUpload{at: start.Add(resendTTL + time.Second)})
	if len(u.saved) != 1 || len(u.order) != 1 {
		t.Errorf("old keys were kept: %d", len(u.saved))
	}
	if err := quick.Check(func(keys []uint8) bool {
		var u savedUploads
		for _, key := range keys {
			u.add(resendKey{1, uploadKey(int(key))}, savedUpload{at: start})
		}
		return len(u.saved) == len(u.order)
	}, nil); err != nil {
		t.Error(err)
	}
}
