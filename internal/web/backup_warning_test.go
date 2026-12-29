// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"testing"

	"github.com/airencracken/comfylib/autobackup"
	"github.com/airencracken/comfylib/autobackup/autobackuptest"
)

// Owners learn that backups have stopped from the page they open first.
// Members never do.
func TestOwnersAreWarnedWhenBackupsStop(t *testing.T) {
	h := newHarness(t)
	h.provisionAdmin("keeper")
	member := h.sessionFor(t, h.seedUser("member").ID)
	autobackuptest.CheckWarning(t, autobackuptest.App{
		Name: "imvault", Front: []string{"/recent", "/gallery", "/admin"}, Settings: []string{"/admin/settings", "/admin/metrics"},
		Use: func(r *autobackup.Runner) { h.srv.Backups = r },
		Get: func(isOwner bool, path string) string {
			if isOwner {
				_, body := h.get(path)
				return body
			}
			_, body := member.get(path)
			return body
		},
	})
}
