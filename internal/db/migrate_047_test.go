// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"path/filepath"
	"strings"
	"testing"
)

// Photos stored before the upgrade keep everything and wait to be looked at;
// the new tables refuse values the app never writes, and go with the content.
func TestPhotoSightsMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old := buildDatabaseBefore(t, path, "047_photo_sights.sql")
	if _, err := old.Exec(`INSERT INTO blobs (sha256, size, object_key, preview_key, created_at) VALUES ('aa', 1, 'o', 'p', 1), ('bb', 1, 'o2', 'p2', 1);
		INSERT INTO photo_looks VALUES ('aa','p',1,NULL,NULL,NULL)`); err != nil {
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
	count := func(table string) (n int) {
		t.Helper()
		if err := database.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count("blobs") != 2 || count("photo_looks") != 1 || count("photo_sights") != 0 || count("photo_faces") != 0 {
		t.Fatal("the upgrade changed what was stored")
	}
	meaning := "x'" + strings.Repeat("01", 512) + "'"
	if _, err := database.Exec("INSERT INTO photo_sights VALUES ('aa','p',1," + meaning + "),('bb','p2',1,NULL);" +
		"INSERT INTO photo_faces VALUES ('aa',0,0,0,1,1,1),('aa',1,0.5,0.5,0.1,0.1,0.7)"); err != nil {
		t.Fatal(err)
	}
	for name, statement := range map[string]string{
		"a short meaning":          "UPDATE photo_sights SET meaning=x'00' WHERE sha256='aa'",
		"a meaning as text":        "UPDATE photo_sights SET meaning='" + strings.Repeat("a", 512) + "' WHERE sha256='aa'",
		"version zero":             "UPDATE photo_sights SET version=0 WHERE sha256='aa'",
		"unknown content":          "INSERT INTO photo_sights VALUES ('zz','p',1,NULL)",
		"a second look":            "INSERT INTO photo_sights VALUES ('aa','p',1,NULL)",
		"a face in no photo":       "INSERT INTO photo_faces VALUES ('zz',0,0,0,1,1,1)",
		"a face twice":             "INSERT INTO photo_faces VALUES ('aa',0,0,0,1,1,1)",
		"a face left of the photo": "INSERT INTO photo_faces VALUES ('bb',0,-0.1,0,1,1,1)",
		"a face below the photo":   "INSERT INTO photo_faces VALUES ('bb',0,0,1.1,1,1,1)",
		"a face without width":     "INSERT INTO photo_faces VALUES ('bb',0,0,0,0,1,1)",
		"a face taller than it":    "INSERT INTO photo_faces VALUES ('bb',0,0,0,1,1.1,1)",
		"a face surer than sure":   "INSERT INTO photo_faces VALUES ('bb',0,0,0,1,1,1.1)",
		"a face at no number":      "INSERT INTO photo_faces VALUES ('bb',-1,0,0,1,1,1)",
	} {
		if _, err := database.Exec(statement); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := database.Exec("DELETE FROM blobs WHERE sha256='aa'"); err != nil {
		t.Fatal(err)
	}
	if count("photo_sights") != 1 || count("photo_faces") != 0 {
		t.Fatal("removed content left something behind")
	}
}
