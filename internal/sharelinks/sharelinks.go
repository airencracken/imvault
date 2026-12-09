// SPDX-License-Identifier: AGPL-3.0-or-later

// Package sharelinks mints the codes in album share links.
//
// A share code is shaped like an API key, "shr_<prefix>_<secret>", for the
// same reasons: the prefix is stored in the clear so a visit touches one row,
// and only a digest of the whole code is kept. A code is shown once, when it
// is made; an owner who loses one makes another and revokes the old one.
package sharelinks

import (
	"time"

	tokens "github.com/airencracken/comfylib/token"
)

// Scheme is the literal prefix every share code starts with.
const Scheme = "shr"

// Lifetimes a share link may have. Every link expires.
const (
	DefaultLifetime = 7 * 24 * time.Hour
	MaxLifetime     = 365 * 24 * time.Hour
	MinLifetime     = time.Hour
)

// MaxActivePerAlbum caps the links an album can have working at once.
const MaxActivePerAlbum = 10

// MaxLabel is the longest note an owner can keep on a link, in characters.
const MaxLabel = 80

// Generated holds the three representations of a freshly minted code.
type Generated = tokens.Prefixed

// Generate mints a new share code.
func Generate() Generated { return tokens.NewPrefixed(Scheme) }

// Split extracts the lookup prefix from a presented code. It reports false for
// anything not shaped like a code we could have issued, so rubbish is refused
// without touching the database.
func Split(full string) (prefix string, ok bool) { return tokens.SplitPrefixed(Scheme, full) }

// Verify reports whether a presented code matches a stored hash, in constant
// time.
func Verify(presented, storedHash string) bool { return tokens.VerifyPrefixed(presented, storedHash) }

// Lifetime turns the owner's choice of days into a lifetime, falling back to
// the default for a blank choice and refusing anything outside the bounds.
func Lifetime(days int) (time.Duration, bool) {
	if days == 0 {
		return DefaultLifetime, true
	}
	lifetime := time.Duration(days) * 24 * time.Hour
	if days < 0 || lifetime < MinLifetime || lifetime > MaxLifetime {
		return 0, false
	}
	return lifetime, true
}

// Choices are the lifetimes offered in the form, in days.
func Choices() []int { return []int{1, 7, 30, 90, 365} }
