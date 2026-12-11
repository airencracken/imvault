// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/airencracken/comfylib/sharelink"
	"github.com/airencracken/comfylib/ui"

	"imvault/internal/models"
	"imvault/internal/storage"
	"imvault/internal/store"
)

const (
	// maxAlbumZipFiles and maxAlbumZipBytes bound one album download. They
	// are checked before anything is sent, so a refusal is a page that says
	// why rather than a zip that stops halfway.
	maxAlbumZipFiles = 1000
	maxAlbumZipBytes = 4 << 30
	// maxConcurrentAlbumZips is how many downloads stream at once.
	maxConcurrentAlbumZips = 2
	// maxZipNameRunes keeps entry names inside what every unzip tool and
	// file system accepts.
	maxZipNameRunes = 120
	// zipSkippedName lists anything that could not be included. It is
	// reserved before the files are named, so no file can take it.
	zipSkippedName = "Not included.txt"
)

// albumZip is one download about to be streamed.
type albumZip struct {
	Album *models.Album
	Files []*models.File
}

// handleAlbumDownload streams the album as a zip to a signed-in viewer,
// holding only the files that viewer may open, as the album page lists them.
func (s *Server) handleAlbumDownload(w http.ResponseWriter, r *http.Request) {
	album, err := s.store.AlbumBySlugUncounted(r.Context(), r.PathValue("slug"))
	user := currentUser(r.Context())
	if errors.Is(err, store.ErrNotFound) || (err == nil && !canViewAlbum(user, album)) {
		s.notFound(w, r, "No album by that name.")
		return
	}
	if err != nil {
		s.log.Error("album download: lookup", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	s.streamAlbumZip(w, r, album, albumFilesForViewer(album.ID, user))
}

// handleSharedDownload streams a share link's album as a zip, if whoever made
// the link allowed it. Guests get the copies without metadata, as they do on
// the page.
func (s *Server) handleSharedDownload(w http.ResponseWriter, r *http.Request) {
	link, album, r, ok := s.resolveShareLink(w, r)
	if !ok {
		return
	}
	if !link.AllowDownload {
		s.fail(w, r, http.StatusForbidden,
			"This link shows the album but does not include downloading it. Ask whoever sent it if you need the files.")
		return
	}
	s.streamAlbumZip(w, r, album, sharedFiles(link))
}

// streamAlbumZip checks the album fits the limits, then streams it.
func (s *Server) streamAlbumZip(w http.ResponseWriter, r *http.Request, album *models.Album, filter store.FileQuery) {
	release, ok := s.albumZips.acquire(r.Context())
	if !ok {
		w.Header().Set("Retry-After", "30")
		s.fail(w, r, http.StatusServiceUnavailable, "Other album downloads are running. Please try again in a minute.")
		return
	}
	defer release()

	download, status, problem, err := s.prepareAlbumZip(r.Context(), album, filter)
	if err != nil {
		s.log.Error("album download: list files", "album", album.ID, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	if problem != "" {
		s.fail(w, r, status, problem)
		return
	}

	noStore(w)
	if viaShareLink(r.Context()) {
		sharelink.SetHeaders(w.Header(), guestPolicy)
	}
	header := w.Header()
	header.Set("Content-Type", "application/zip")
	header.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": zipArchiveName(album.Title)}))
	w.WriteHeader(http.StatusOK)
	written, skipped, err := s.writeAlbumZip(r.Context(), w, download.Files)
	if err != nil {
		// The status has gone, so all that is left is to stop. A client that
		// went away is the usual reason and is not worth more than a note.
		s.log.Info("album download: stopped", "album", album.ID, "files", written, "error", err)
		return
	}
	s.log.Info("album downloaded", "album", album.ID, "files", written, "skipped", skipped, "guest", viaShareLink(r.Context()))
}

// prepareAlbumZip lists what the download will hold, or says why it cannot
// be made and with which status.
func (s *Server) prepareAlbumZip(ctx context.Context, album *models.Album, filter store.FileQuery) (albumZip, int, string, error) {
	download := albumZip{Album: album}
	total, err := s.store.CountFiles(ctx, filter)
	if err != nil {
		return download, 0, "", err
	}
	if total == 0 {
		return download, http.StatusNotFound, "There is nothing in this album you can download yet.", nil
	}
	if total > maxAlbumZipFiles {
		return download, http.StatusUnprocessableEntity, fmt.Sprintf(
			"This album has %d files, and a download can hold at most %d. Open the files you need from the album page.",
			total, maxAlbumZipFiles), nil
	}
	filter.Limit = maxAlbumZipFiles
	download.Files, err = s.store.ListFiles(ctx, filter)
	if err != nil {
		return download, 0, "", err
	}
	var size int64
	for _, f := range download.Files {
		size += f.Size
	}
	if size > maxAlbumZipBytes {
		return download, http.StatusUnprocessableEntity, fmt.Sprintf(
			"This album comes to %s, and a download can be at most %s. Open the files you need from the album page.",
			ui.Size(size), ui.Size(maxAlbumZipBytes)), nil
	}
	return download, 0, "", nil
}

// writeAlbumZip streams the files into a zip. A file whose metadata cannot
// be removed, or whose content is missing, is left out and listed in a note
// at the end, since the response has already said it worked.
func (s *Server) writeAlbumZip(ctx context.Context, w io.Writer, files []*models.File) (int, int, error) {
	archive := zip.NewWriter(w)
	names := zipNamer{used: map[string]bool{strings.ToLower(zipSkippedName): true}}
	var skipped []string
	written := 0
	budget := int64(maxAlbumZipBytes)
	for _, file := range files {
		name := names.name(file)
		n, reason, err := s.writeZipEntry(ctx, archive, file, name, budget)
		if err != nil {
			return written, len(skipped), err
		}
		if reason != "" {
			skipped = append(skipped, name+": "+reason)
			continue
		}
		budget -= n
		written++
	}
	if len(skipped) > 0 {
		note, err := archive.Create(zipSkippedName)
		if err != nil {
			return written, len(skipped), err
		}
		body := "These files are in the album but are not in this download:\n\n" + strings.Join(skipped, "\n") + "\n"
		if _, err := io.WriteString(note, body); err != nil {
			return written, len(skipped), err
		}
	}
	return written, len(skipped), archive.Close()
}

// writeZipEntry adds one file. It returns why the file was left out, or an
// error once the response itself can no longer be written.
func (s *Server) writeZipEntry(ctx context.Context, archive *zip.Writer, file *models.File, name string, budget int64) (int64, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	key, err := s.objectKeyFor(ctx, file, file.ObjectKey)
	if err != nil {
		s.log.Warn("album download: metadata could not be removed", "id", file.ID, "error", err)
		return 0, "its camera details or location could not be removed", nil
	}
	object, err := s.objects.Open(ctx, key)
	if err != nil {
		if !errors.Is(err, storage.ErrNotFound) {
			s.log.Error("album download: open", "id", file.ID, "error", err)
		}
		return 0, "its content could not be read", nil
	}
	defer s.closeLogged(object, "stored object")
	entry, err := archive.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: file.CreatedAt})
	if err != nil {
		return 0, "", err
	}
	// The limit was checked against the sizes on record. A copy without
	// metadata is never larger in practice, but the budget holds the line if
	// one ever were.
	n, err := io.Copy(entry, io.LimitReader(object, budget+1))
	if err != nil {
		return n, "", err
	}
	if n > budget {
		return n, "", errors.New("album download: over the size limit")
	}
	return n, "", nil
}

// zipNamer gives each file a safe, unique name in the archive.
type zipNamer struct {
	used map[string]bool
}

func (z *zipNamer) name(file *models.File) string {
	base := safeZipName(file.OriginalName)
	if base == "" {
		kind := "photo"
		if file.IsVideo() {
			kind = "clip"
		}
		base = kind + "-" + file.ID
		if ext := safeZipName(strings.TrimPrefix(file.Ext, ".")); ext != "" {
			base += "." + ext
		}
	}
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	candidate := base
	for i := 2; z.used[strings.ToLower(candidate)]; i++ {
		candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
	}
	z.used[strings.ToLower(candidate)] = true
	return candidate
}

// safeZipName reduces a name to a single plain file name: no directories, no
// way to climb out of the folder it is unpacked into, nothing a file system
// rejects. It returns "" when nothing usable is left.
func safeZipName(name string) string {
	name = strings.ToValidUTF8(name, "")
	name = strings.Map(func(r rune) rune {
		switch {
		case r == '/' || r == '\\' || r == ':' || unicode.IsControl(r):
			return '_'
		case strings.ContainsRune(`<>"|?*`, r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	if utf8.RuneCountInString(name) > maxZipNameRunes {
		ext := path.Ext(name)
		if utf8.RuneCountInString(ext) > 16 {
			ext = ""
		}
		runes := []rune(strings.TrimSuffix(name, ext))
		name = strings.TrimRight(string(runes[:maxZipNameRunes-utf8.RuneCountInString(ext)]), " .") + ext
	}
	if strings.Trim(name, "_") == "" {
		return ""
	}
	return name
}

// zipArchiveName is what the browser saves the download as.
func zipArchiveName(title string) string {
	name := safeZipName(title)
	if name == "" {
		name = "album"
	}
	return name + ".zip"
}
