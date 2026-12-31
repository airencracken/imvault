// SPDX-License-Identifier: AGPL-3.0-or-later
package web

import (
	"context"
	"errors"
	"github.com/airencracken/comfylib/autobackup"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupStatusIsAdminOnly(t *testing.T) {
	h := newHarness(t)
	h.provisionAdmin("keeper")
	cfg, err := autobackup.Load("imvault", t.TempDir(), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	h.srv.Backups, err = autobackup.New(cfg, func(context.Context, string, int64) error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, body := h.get("/admin/settings")
	if resp.StatusCode != 200 || !strings.Contains(body, cfg.Directory) || !strings.Contains(body, "No automatic backup has succeeded") {
		t.Fatal(resp.StatusCode, body)
	}
	member := h.sessionFor(t, h.seedUser("member").ID)
	resp, body = member.get("/admin/settings")
	if resp.StatusCode != 403 || strings.Contains(body, cfg.Directory) {
		t.Fatal(resp.StatusCode, body)
	}
	for _, path := range []string{"/healthz", "/about"} {
		_, body = member.get(path)
		if strings.Contains(body, cfg.Directory) {
			t.Fatal("private backup status leaked", path)
		}
	}
}

func TestSettingsShowTheLastUpgradeBackup(t *testing.T) {
	h := newHarness(t)
	h.provisionAdmin("keeper")
	cfg, err := autobackup.Load("imvault", t.TempDir(), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	h.srv.Backups, err = autobackup.New(cfg, func(context.Context, string, int64) error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, body := h.get("/admin/settings"); strings.Contains(body, "Last backup before an upgrade") {
		t.Fatal("shows a backup that was never made")
	}
	u := autobackup.Upgrade{
		App: "imvault", Directory: cfg.Directory, Version: "9.9.9",
		Pending: func(context.Context) (string, error) { return "046", nil },
		Snapshot: func(_ context.Context, dest string, _ int64) error {
			return errors.Join(os.Mkdir(dest, 0o700), os.WriteFile(filepath.Join(dest, "imvault.db"), []byte("db"), 0o600))
		},
	}
	if err := u.Run(t.Context(), func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	// The server upgrades first, then starts its backups.
	if h.srv.Backups, err = autobackup.New(cfg, func(context.Context, string, int64) error { return nil }, nil); err != nil {
		t.Fatal(err)
	}
	if _, body := h.get("/admin/settings"); !strings.Contains(body, "Last backup before an upgrade") || !strings.Contains(body, "before Imvault 9.9.9 (") {
		t.Fatal(body)
	}
}
