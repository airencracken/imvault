// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"imvault/internal/media"
)

func TestDocumentUploadsAreRejectedBeforeExternalMedia(t *testing.T) {
	h := newHarness(t)
	recorder := &documentUploadVideo{}
	h.srv.media.Video = recorder
	h.get("/")
	user := h.seedUser("uploader")
	key := h.seedKey(user.ID, "document rejection", nil)

	// These inert document headers have no rendering instructions. The names
	// exercise image and video extensions on the same byte-based upload path.
	files := []uploadFile{
		{name: "postscript.jpg", data: []byte("%!PS-Adobe-3.0\n%%Pages: 0\n%%EOF\n")},
		{name: "encapsulated.png", data: []byte("%!PS-Adobe-3.0 EPSF-3.0\n%%BoundingBox: 0 0 1 1\n%%EOF\n")},
		{name: "document.mp4", data: []byte("%PDF-1.7\n%%EOF\n")},
	}

	response, body := h.uploadFiles(map[string]string{}, files)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, `data-saved="0" data-skipped="0" data-failed="3"`) {
		t.Errorf("anonymous browser upload status %d: %s", response.StatusCode, truncate(body))
	}

	for _, file := range files {
		t.Run(file.name, func(t *testing.T) {
			resp, raw := h.apiUpload(key, nil, map[string][]byte{file.name: file.data})
			if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(raw), file.name) {
				t.Errorf("API upload status %d: %s", resp.StatusCode, truncate(string(raw)))
			}
		})
	}

	if called := recorder.calls.Load(); called != 0 {
		t.Errorf("document uploads reached the external media processor %d times", called)
	}
	stats, err := h.store.BlobSummary(t.Context())
	if err != nil || stats.Files != 0 || stats.Blobs != 0 {
		t.Fatalf("rejected uploads left database records: %+v, %v", stats, err)
	}
	if stored := countStoredObjects(t, h.dataDir); stored != 0 {
		t.Errorf("rejected uploads left %d objects on disk", stored)
	}
}

type documentUploadVideo struct {
	calls atomic.Int32
}

func (*documentUploadVideo) Available() bool { return true }

func (v *documentUploadVideo) called() error {
	v.calls.Add(1)
	return errors.New("document reached external media processing")
}

func (v *documentUploadVideo) Probe(context.Context, string) (media.VideoInfo, error) {
	return media.VideoInfo{}, v.called()
}

func (v *documentUploadVideo) Poster(context.Context, string, time.Duration, int) ([]byte, error) {
	return nil, v.called()
}

func (v *documentUploadVideo) Scrub(context.Context, string, string) error {
	return v.called()
}
