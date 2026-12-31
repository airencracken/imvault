// SPDX-License-Identifier: AGPL-3.0-or-later

package scripts

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// pullDebian runs the script with a docker that refuses the first refusals pulls.
func pullDebian(t *testing.T, refusals string) (image string, asked []string, err error) {
	t.Helper()
	dir := t.TempDir()
	fake := "#!/bin/sh\n[ \"$1 $2\" = 'pull -q' ] || exit 9\necho \"$3\" >> \"$ASKED\"\n[ \"$(wc -l < \"$ASKED\")\" -gt \"$REFUSALS\" ] || { echo 'toomanyrequests: Data limit exceeded' >&2; exit 1; }\necho \"$3\"\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(fake), 0o700); err != nil { //nolint:gosec // The fake must be executable.
		t.Fatal(err)
	}
	log := filepath.Join(dir, "asked")
	cmd := exec.CommandContext(t.Context(), "sh", "release/debian-image.sh")
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "ASKED="+log, "REFUSALS="+refusals, "DEBIAN_IMAGE_WAIT=0")
	out, err := cmd.Output()
	raw, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(out), strings.Fields(string(raw)), err
}

func TestDebianImageComesFromTheNextRegistryWhenOneRefuses(t *testing.T) {
	t.Parallel()
	official := regexp.MustCompile(`^(public\.ecr\.aws/docker/library|mirror\.gcr\.io/library|docker\.io/library)/debian:trixie-slim@(sha256:[0-9a-f]{64})$`)
	for refusals, tries := range map[string]int{"0": 1, "1": 2, "2": 3, "3": 4, "8": 9} {
		image, asked, err := pullDebian(t, refusals)
		if err != nil || len(asked) != tries || image != asked[tries-1]+"\n" {
			t.Errorf("after %s refusals: %q from %q, %v", refusals, image, asked, err)
		}
	}
	image, asked, err := pullDebian(t, "99")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || image != "" || len(asked) != 9 {
		t.Fatalf("with every registry refusing: %q after %d tries, %v", image, len(asked), err)
	}
	var digests []string
	for _, name := range asked {
		match := official.FindStringSubmatch(name)
		if match == nil {
			t.Fatalf("%s is not a pinned official image", name)
		}
		digests = append(digests, match[2])
	}
	if len(slices.Compact(digests)) != 1 || len(slices.Compact(asked[:3])) != 3 {
		t.Fatalf("the registries are asked for different images, or one twice: %q", asked)
	}
}
