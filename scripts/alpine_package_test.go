// SPDX-License-Identifier: AGPL-3.0-or-later

package scripts_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// abuild reads the APKBUILD outside this repository, so nothing else notices
// when it names a release that never existed, a checksum for another archive,
// or a file that has moved.
func TestAlpinePackageNamesARealReleaseAndFiles(t *testing.T) {
	raw, err := os.ReadFile("../contrib/alpine/APKBUILD")
	if err != nil {
		t.Fatal(err)
	}
	recipe := string(raw)
	version := regexp.MustCompile(`(?m)^pkgver=(\d+\.\d+\.\d+)$`).FindStringSubmatch(recipe)
	if version == nil {
		t.Fatal("pkgver is not a release version")
	}
	if _, err := os.Stat("../docs/release-notes/" + version[1] + ".md"); err != nil {
		t.Errorf("pkgver %s has no release notes: %v", version[1], err)
	}
	sums := regexp.MustCompile(`(?s)sha512sums="\n([0-9a-f]{128})  (\S+)\n"`).FindStringSubmatch(recipe)
	if sums == nil || sums[2] != "imvault-"+version[1]+".tar.gz" {
		t.Errorf("the checksum does not name the %s archive: %q", version[1], sums)
	}
	if !strings.Contains(recipe, "-X main.version=$pkgver") {
		t.Error("the packaged binary would not report its version")
	}
	installed := regexp.MustCompile(`(?m)^\tinstall -Dm\d+ (\S+) "\$pkgdir`).FindAllStringSubmatch(recipe, -1)
	if len(installed) < 5 {
		t.Fatalf("only %d files installed", len(installed))
	}
	for _, file := range installed {
		if file[1] == "imvault" {
			continue // the binary build() writes
		}
		if _, err := os.Stat("../" + file[1]); err != nil {
			t.Errorf("the package installs a missing file: %v", err)
		}
	}
}
