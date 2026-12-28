// SPDX-License-Identifier: AGPL-3.0-or-later

// Package apikeys generates and verifies the bearer tokens used by the
// programmatic API.
//
// A key looks like "imv_<prefix>_<secret>". The prefix is stored in the clear
// and indexed, so a lookup touches a single row; only the SHA-256 of the whole
// key is stored, so a database leak does not yield usable credentials.
//
// The shape is shared with invitations, so the implementation lives in
// comfylib's token package and this is the scheme that names it.
package apikeys

import (
	"github.com/airencracken/comfylib/apiscope"
	tokens "github.com/airencracken/comfylib/token"
)

// Scheme is the literal prefix every key starts with.
const Scheme = "imv"

// Generated holds the three representations of a freshly minted key.
type Generated = tokens.Prefixed

// Generate mints a new API key.
func Generate() Generated { return tokens.NewPrefixed(Scheme) }

// Hash returns the storage hash for a full key.
func Hash(full string) string { return tokens.Hash(full) }

// Split extracts the lookup prefix from a presented key. It reports false for
// anything that is not shaped like a key we could have issued.
func Split(full string) (prefix string, ok bool) { return tokens.SplitPrefixed(Scheme, full) }

// Verify reports whether presented matches the stored hash for a key, using a
// constant-time comparison.
func Verify(presented, storedHash string) bool {
	return tokens.VerifyPrefixed(presented, storedHash)
}

// The scopes a key may hold. Every API route names exactly one of them.
const (
	// ScopeRead covers every API route that only reads: the account, files,
	// albums, tags, trash, "On this day", and thumbnails and downloads
	// fetched with the key.
	ScopeRead = "read"
	// ScopeUpload covers POST /api/v1/upload and nothing else.
	ScopeUpload = "upload"
	// ScopeWrite covers every API route that changes or removes data.
	ScopeWrite = "write"
)

// Terms is the current wording of what keys may do. Terms 1 covered only the
// owner's own photos, albums, tags and trash, so a key made under it cannot
// search until its owner connects again or makes a new one. Raise it whenever a
// route shows more than the wording before it said.
const Terms = 2

// Scopes is Imvault's declared scope set, with the wording the keys page shows.
var Scopes = apiscope.MustDeclare(
	apiscope.Scope{Name: ScopeRead, Label: "Read",
		Description: "See your account, photos, albums, tags and trash, and fetch their thumbnails and downloads. Search your photos, and the titles and descriptions of every album you can see, including ones other people share. See the photos and clips members share with everyone, with their descriptions, who added them and, where the owner shows it, when they were taken."},
	apiscope.Scope{Name: ScopeUpload, Label: "Upload",
		Description: "Add new photos and clips, optionally into an album. Cannot change or delete anything."},
	apiscope.Scope{Name: ScopeWrite, Label: "Change",
		Description: "Edit, tag, move to trash, restore and delete photos, and create, change and delete albums."},
)

// Bearer reads a key from Authorization: Bearer or X-API-Key, refusing
// anything that is not shaped like a key Imvault issued.
var Bearer = apiscope.Bearer{Header: "X-API-Key", Shape: apiscope.Prefixed(Scheme)}
