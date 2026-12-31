// SPDX-License-Identifier: AGPL-3.0-or-later

package scripts

import (
	"os"
	"strings"
	"testing"
)

// The weights compiled into Imvault are other people's work, so the archives,
// the packages and the container each carry their licenses.
func TestPictureNetLicensesShipWithEveryBuild(t *testing.T) {
	read := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile("../" + path)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const licenses = "internal/picturenet/weights/LICENSES.txt"
	for _, want := range []string{"Microsoft Corporation", "2021 OpenAI", "2020 Shiqi Yu", "Permission is hereby granted"} {
		if !strings.Contains(read(licenses), want) {
			t.Errorf("the licenses lack %q", want)
		}
	}
	if got := strings.Count(read(".goreleaser.yaml"), "- src: "+licenses); got != 2 {
		t.Errorf("the release configuration names the licenses %d times, not for the archives and the packages", got)
	}
	if !strings.Contains(read("Dockerfile"), "COPY "+licenses+" ") {
		t.Error("the container lacks the licenses")
	}
}
