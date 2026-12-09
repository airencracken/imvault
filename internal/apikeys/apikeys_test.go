// SPDX-License-Identifier: AGPL-3.0-or-later

package apikeys

import (
	"strings"
	"testing"
)

func TestGenerateProducesUsableKeys(t *testing.T) {
	seen := map[string]bool{}

	for i := 0; i < 200; i++ {
		gen := Generate()

		if !strings.HasPrefix(gen.Full, Scheme+"_") {
			t.Fatalf("key %q does not start with the scheme", gen.Full)
		}
		if gen.Hash == "" {
			t.Fatal("no hash produced")
		}

		prefix, ok := Split(gen.Full)
		if !ok {
			t.Fatalf("Split rejected a freshly generated key %q", gen.Full)
		}
		if prefix != gen.Prefix {
			t.Errorf("Split prefix = %q, want %q", prefix, gen.Prefix)
		}
		if !Verify(gen.Full, gen.Hash) {
			t.Errorf("Verify rejected a freshly generated key %q", gen.Full)
		}

		if seen[gen.Full] {
			t.Fatalf("generated a duplicate key after %d iterations", i)
		}
		seen[gen.Full] = true
	}
}

func TestSplitRejectsMalformed(t *testing.T) {
	valid := Generate().Full

	tests := []struct {
		name string
		key  string
	}{
		{"empty", ""},
		{"too few parts", "imv_abc"},
		{"too many parts", valid + "_extra"},
		{"wrong scheme", strings.Replace(valid, "imv_", "xxx_", 1)},
		{"short prefix", "imv_abc_def"},
		{"truncated secret", valid[:len(valid)-1]},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := Split(tc.key); ok {
				t.Errorf("Split(%q) accepted a malformed key", tc.key)
			}
		})
	}
}

func TestVerifyRejectsWrongKey(t *testing.T) {
	a := Generate()
	b := Generate()

	if Verify(b.Full, a.Hash) {
		t.Error("a different key verified against the stored hash")
	}
	if Verify(a.Full, b.Hash) {
		t.Error("a key verified against another key's hash")
	}
	if Verify("", a.Hash) {
		t.Error("an empty key verified")
	}
	if Verify(a.Full, "") {
		t.Error("a key verified against an empty hash")
	}
}

func TestHashIsStable(t *testing.T) {
	// A known digest pins the algorithm and encoding: a stored hash written by
	// one release has to verify under the next. Comparing Hash with itself
	// would pass whatever it computed.
	// The digest was computed independently, with Python's hashlib.
	const key = "imv_abcdefghijkl_0123456789abcdefghijklmnopqrstuv"
	const want = "d1c122f275b40cf7328357bc4a2ae9605c394624153db419036a16d0c9c88ce3"
	if got := Hash(key); got != want {
		t.Fatalf("Hash(%q) = %s, want %s", key, got, want)
	}
	if Hash(key) == Hash(key+"x") {
		t.Error("Hash ignores the trailing character")
	}
}

// Keys minted by earlier releases are stored only as digests, so the shape and
// digest rules must keep accepting them. The fixture was shaped by hand like
// an old key, and its digest computed independently with Python's hashlib.
func TestKeysIssuedByEarlierReleasesStillVerify(t *testing.T) {
	const key = "imv_0a1b2c3d4e5f_0123456789abcdefghijklmnopqrstuv"
	const stored = "da1133fda869051459c2d13921405b5cfbe1c5eb384929225a53c6dd2aac80bd"
	prefix, ok := Split(key)
	if !ok || prefix != "0a1b2c3d4e5f" {
		t.Fatalf("Split(%q) = %q, %v", key, prefix, ok)
	}
	if !Verify(key, stored) {
		t.Fatal("a stored key no longer verifies")
	}
}

// The declared scopes are a stored contract: renaming one would make every
// key holding it unreadable, so they are pinned here.
func TestScopesAreDeclared(t *testing.T) {
	var names []string
	for _, scope := range Scopes.Scopes() {
		names = append(names, scope.Name)
		if scope.Label == "" || scope.Description == "" {
			t.Errorf("%s has no wording for the keys page", scope.Name)
		}
	}
	if strings.Join(names, ",") != "read,upload,write" {
		t.Fatalf("declared scopes %v", names)
	}
	if Scopes.All().String() != "read upload write" {
		t.Fatalf("full access is stored as %q", Scopes.All().String())
	}
}

func TestBearerAcceptsOnlyImvaultKeys(t *testing.T) {
	key := Generate().Full
	if !Bearer.Shape(key) {
		t.Fatal("a freshly generated key was refused")
	}
	for _, bad := range []string{"", "imv_", "wit_" + key[4:], key + "x", strings.ToUpper(key), "tds_" + strings.Repeat("a", 64)} {
		if Bearer.Shape(bad) {
			t.Errorf("%q passed the shape check", bad)
		}
	}
	if Bearer.Header != "X-API-Key" {
		t.Fatalf("alternate header %q", Bearer.Header)
	}
}
