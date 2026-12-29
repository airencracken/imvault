// SPDX-License-Identifier: AGPL-3.0-or-later
package scripts

import (
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// CI spreads the mutation entries over parallel jobs. Together those jobs must
// test every table that make test-mutations tests.
func TestMutationShardsCoverEveryTable(t *testing.T) {
	raw, err := os.ReadFile("../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	makefile := string(raw)
	targets := regexp.MustCompile(`(?m)^test-mutations: ([a-z -]+?) ##`).FindStringSubmatch(makefile)
	tables := regexp.MustCompile(`(?m)^MUTATION_TABLES := \$\(addprefix scripts/mutations/,([a-z. ]+)\)$`).FindStringSubmatch(makefile)
	if targets == nil || tables == nil {
		t.Fatal("the Makefile lacks test-mutations or MUTATION_TABLES")
	}
	var want []string
	for _, target := range strings.Fields(targets[1]) {
		recipe := regexp.MustCompile(`(?m)^` + target + `:[^\n]*\n\t\$\(MUTATE\) ([^\n]+)$`).FindStringSubmatch(makefile)
		if recipe == nil {
			t.Fatalf("%s does not run the mutation tool", target)
		}
		for _, table := range strings.Fields(recipe[1]) {
			want = append(want, strings.TrimPrefix(table, "scripts/mutations/"))
		}
	}
	got := strings.Fields(tables[1])
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("CI's shards cover %q, but test-mutations covers %q", got, want)
	}

	workflow, err := os.ReadFile("../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	matrix := regexp.MustCompile(`(?m)^\s+shard: \[([0-9, ]+)\]\n\s+shards: \[([0-9]+)\]$`).FindStringSubmatch(string(workflow))
	if matrix == nil {
		t.Fatal("release.yml has no mutation shard matrix")
	}
	count, err := strconv.Atoi(matrix[2])
	if err != nil {
		t.Fatal(err)
	}
	var every []string
	for i := range count {
		every = append(every, strconv.Itoa(i))
	}
	if matrix[1] != strings.Join(every, ", ") {
		t.Fatalf("release.yml runs shards %s of %d", matrix[1], count)
	}
	if !strings.Contains(string(workflow), `make test-mutation-shard MUTATION_SHARD="${{ matrix.shard }}/${{ matrix.shards }}" || exit 1`) {
		t.Fatal("release.yml does not run each shard")
	}
}

// The image pulled ahead, with retries, is the one the package test runs in.
func TestDebianImageIsPulledBeforeItRuns(t *testing.T) {
	workflow, err := os.ReadFile("../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	images := regexp.MustCompile(`\S*debian:trixie-slim@sha256:[0-9a-f]+`).FindAllString(string(workflow), -1)
	if len(images) != 4 || len(slices.Compact(images)) != 1 {
		t.Fatalf("the Debian check pulls and runs different images: %q", images)
	}
}
