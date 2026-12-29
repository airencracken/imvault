// SPDX-License-Identifier: AGPL-3.0-or-later

package maintenance

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"

	"github.com/airencracken/comfylib/autobackup"

	"imvault/internal/storage"
)

// errOverBudget means that the copy ran past its limit partway, which only
// happens when previews, whose sizes are not recorded, make the difference.
var errOverBudget = errors.New("the copy ran past its limit")

// checkOriginals refuses a collection that cannot fit before any photo is
// copied. used is what the database and key already take.
func checkOriginals(entries []Object, limit, remaining int64) error {
	used := limit - remaining
	need := used
	for _, entry := range entries {
		if entry.Size <= 0 {
			continue
		}
		if entry.Size > math.MaxInt64-need {
			need = math.MaxInt64
			break
		}
		need += entry.Size
	}
	if need > limit {
		return &autobackup.LimitError{Limit: limit, Need: need}
	}
	return nil
}

func remainingCopyBudget(stage string, limit int64) (*int64, error) {
	whole := limit
	var used int64
	if limit == 0 {
		return nil, nil
	}
	for _, name := range []string{"imvault.db", "secret.key"} {
		info, err := os.Stat(filepath.Join(stage, name))
		if err != nil {
			return nil, err
		}
		used += info.Size()
		if info.Size() > limit {
			return nil, &autobackup.LimitError{Limit: whole, Need: used}
		}
		limit -= info.Size()
	}
	return &limit, nil
}

type copyBudgetBackend struct {
	storage.Backend
	remaining *int64
}

func (b *copyBudgetBackend) Save(ctx context.Context, key string, r io.Reader) (int64, error) {
	return b.Backend.Save(ctx, key, &copyBudgetReader{r, b.remaining})
}

type copyBudgetReader struct {
	r         io.Reader
	remaining *int64
}

func (r *copyBudgetReader) Read(p []byte) (int, error) {
	if *r.remaining == 0 {
		var probe [1]byte
		n, err := r.r.Read(probe[:])
		if n > 0 {
			return 0, errOverBudget
		}
		return 0, err
	}
	if int64(len(p)) > *r.remaining {
		p = p[:int(*r.remaining)]
	}
	n, err := r.r.Read(p)
	*r.remaining -= int64(n)
	return n, err
}
