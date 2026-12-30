// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"path/filepath"
	"strings"
	"testing"
)

// Photos stored before the upgrade keep everything and wait to be measured;
// the new tables refuse values the app never writes.
func TestPhotoLooksMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old := buildDatabaseBefore(t, path, "046_photo_looks.sql")
	if _, err := old.Exec(`INSERT INTO users (id, username, password_hash, created_at) VALUES (1, 'olive', 'h', 1);
		INSERT INTO blobs (sha256, size, object_key, preview_key, created_at) VALUES ('aa', 1, 'o', 'p', 1), ('bb', 1, 'o2', 'p2', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	var blobs, looks int
	if err := database.QueryRow("SELECT (SELECT count(*) FROM blobs), (SELECT count(*) FROM photo_looks)").Scan(&blobs, &looks); err != nil || blobs != 2 || looks != 0 {
		t.Fatal("after the upgrade", blobs, looks, err)
	}
	grid := "x'" + strings.Repeat("00", 256) + "'"
	for name, statement := range map[string]string{
		"a hash without a grid":   "INSERT INTO photo_looks VALUES ('aa','p',1,5,NULL,NULL)",
		"a grid without a hash":   "INSERT INTO photo_looks VALUES ('aa','p',1,NULL," + grid + ",NULL)",
		"a short grid":            "INSERT INTO photo_looks VALUES ('aa','p',1,5,x'00',NULL)",
		"sharpness over one":      "INSERT INTO photo_looks VALUES ('aa','p',1,5," + grid + ",1.1)",
		"version zero":            "INSERT INTO photo_looks VALUES ('aa','p',0,5," + grid + ",0.5)",
		"unknown content":         "INSERT INTO photo_looks VALUES ('zz','p',1,NULL,NULL,NULL)",
		"a photo unlike itself":   "INSERT INTO photos_different VALUES (1,'aa','aa')",
		"a pair the wrong way":    "INSERT INTO photos_different VALUES (1,'bb','aa')",
		"an answer from nobody":   "INSERT INTO photos_fine VALUES (9,'aa')",
		"an answer about nothing": "INSERT INTO photos_fine VALUES (1,'zz')",
	} {
		if _, err := database.Exec(statement); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := database.Exec("INSERT INTO photo_looks VALUES ('aa','p',1,-5," + grid + ",0.5);" +
		"INSERT INTO photos_different VALUES (1,'aa','bb'); INSERT INTO photos_fine VALUES (1,'aa'); DELETE FROM blobs WHERE sha256='aa'"); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := database.QueryRow("SELECT (SELECT count(*) FROM photo_looks)+(SELECT count(*) FROM photos_different)+(SELECT count(*) FROM photos_fine)").Scan(&left); err != nil || left != 0 {
		t.Fatal("removed content left something behind", left, err)
	}
}
