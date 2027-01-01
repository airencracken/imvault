// SPDX-License-Identifier: AGPL-3.0-or-later

package maintenance

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/airencracken/comfylib/autobackup"

	"imvault/internal/storage"
)

type countingSource struct {
	storage.Backend
	opened int
}

func (c *countingSource) Open(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	c.opened++
	return c.Backend.Open(ctx, key)
}

// A collection over the limit used to be copied up to the limit, thrown away
// and copied again 15 minutes later.
func TestACollectionThatCannotFitIsNotCopied(t *testing.T) {
	f := newFixture(t)
	if _, err := f.store.DB().Exec("UPDATE blobs SET size = ?", int64(7<<30)); err != nil {
		t.Fatal(err)
	}
	source := &countingSource{Backend: f.objects}
	err := BackupLimited(t.Context(), f.cfg, f.store, source, filepath.Join(t.TempDir(), "out"), 5<<30, io.Discard)
	var over *autobackup.LimitError
	if !errors.As(err, &over) || over.Limit != 5<<30 || over.Need < 7<<30 || over.Archive {
		t.Fatal(err)
	}
	if source.opened != 0 {
		t.Fatal("copied anyway", source.opened)
	}
}

// compact gives back the pages migrations left free, as the copy in a backup
// does, so the two are the same size.
func compact(t *testing.T, f fixture) {
	t.Helper()
	if _, err := f.store.DB().Exec("VACUUM"); err != nil {
		t.Fatal(err)
	}
}

// Preview sizes are not recorded, so they can pass the limit partway.
func TestRunningOverTheLimitPartwayIsALimit(t *testing.T) {
	f := newFixture(t)
	compact(t, f)
	whole := filepath.Join(t.TempDir(), "whole")
	if err := BackupLimited(t.Context(), f.cfg, f.store, f.objects, whole, 10<<20, io.Discard); err != nil {
		t.Fatal(err)
	}
	var total int64
	if err := filepath.WalkDir(whole, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		total += info.Size()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fixed := int64(0)
	for _, name := range []string{"imvault.db", "secret.key"} {
		info, err := os.Stat(filepath.Join(whole, name))
		if err != nil {
			t.Fatal(err)
		}
		fixed += info.Size()
	}
	var originals int64
	if err := f.store.DB().QueryRow("SELECT sum(size) FROM blobs").Scan(&originals); err != nil {
		t.Fatal(err)
	}
	const slack = 20 // The manifest's time has up to nine decimals.
	for name, limit := range map[string]int64{"a preview": fixed + originals + 1, "the manifest": total - slack} {
		err := BackupLimited(t.Context(), f.cfg, f.store, f.objects, filepath.Join(t.TempDir(), "out"), limit, io.Discard)
		var over *autobackup.LimitError
		if !errors.As(err, &over) || over.Limit != limit || over.Need != 0 {
			t.Errorf("%s over %d: %v", name, limit, err)
		}
	}
	if err := BackupLimited(t.Context(), f.cfg, f.store, f.objects, filepath.Join(t.TempDir(), "out"), total+slack, io.Discard); err != nil {
		t.Error("enough was refused", err)
	}
}

func TestCheckOriginals(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		sizes []int64
		used  int64
		need  int64 // 0 when it fits
	}{
		"empty": {nil, 10, 0}, "exactly": {[]int64{40, 50}, 10, 0}, "one over": {[]int64{40, 51}, 10, 101},
		"unknown previews": {[]int64{-1, -1, 91}, 10, 101}, "overflow": {[]int64{math.MaxInt64, math.MaxInt64}, 10, math.MaxInt64},
	} {
		var entries []Object
		for _, size := range test.sizes {
			entries = append(entries, Object{Size: size})
		}
		err := checkOriginals(entries, 100, 100-test.used)
		var over *autobackup.LimitError
		if test.need == 0 && err != nil || test.need != 0 && (!errors.As(err, &over) || over.Need != test.need || over.Limit != 100) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
