// SPDX-License-Identifier: AGPL-3.0-or-later

package scripts_test

import (
	"os/exec"
	"testing"
)

// The viewer's own decisions run under node, here as well as in make test-js,
// so that the mutation tables can reach them.
func TestViewerDecisions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	if out, err := exec.Command(node, "--test", "../internal/web/static/js/viewer.test.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
