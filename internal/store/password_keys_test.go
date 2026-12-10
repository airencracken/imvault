// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"imvault/internal/apikeys"
)

func seedStoreKey(t *testing.T, s *Store, ctx context.Context, userID int64, name string) {
	t.Helper()
	gen := apikeys.Generate()
	if _, err := s.CreateAPIKey(ctx, userID, name, gen.Prefix, gen.Hash, nil, apikeys.Scopes.All()); err != nil {
		t.Fatal(err)
	}
}

func keyCount(t *testing.T, s *Store, ctx context.Context, userID int64) int {
	t.Helper()
	keys, err := s.APIKeysByUser(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	return len(keys)
}

// A reset, by link or by the set-password command, revokes the account's API
// keys and nobody else's. A member changing their own password keeps theirs.
func TestResetsRevokeAPIKeysAndChangesKeepThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		revokes bool
		apply   func(*Store, context.Context, int64) error
	}{
		{"reset link", true, func(s *Store, ctx context.Context, _ int64) error {
			_, err := s.ResetPassword(ctx, "reset-hash", "replacement-hash", time.Now())
			return err
		}},
		{"set-password command", true, func(s *Store, ctx context.Context, id int64) error {
			return s.ResetPasswordFor(ctx, id, "replacement-hash")
		}},
		{"own change", false, func(s *Store, ctx context.Context, id int64) error {
			return s.SetPassword(ctx, id, "replacement-hash")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, ctx := newTestStore(t)
			alice := mustUser(t, s, ctx, "alice")
			bob := mustUser(t, s, ctx, "bob")
			seedStoreKey(t, s, ctx, alice.ID, "widget")
			seedStoreKey(t, s, ctx, alice.ID, "uploader")
			seedStoreKey(t, s, ctx, bob.ID, "bob's")
			if err := s.CreateAuthToken(ctx, alice.ID, TokenPasswordReset, "reset-hash", time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			if err := tc.apply(s, ctx, alice.ID); err != nil {
				t.Fatal(err)
			}
			want := 2
			if tc.revokes {
				want = 0
			}
			if n := keyCount(t, s, ctx, alice.ID); n != want {
				t.Errorf("alice holds %d keys, want %d", n, want)
			}
			if n := keyCount(t, s, ctx, bob.ID); n != 1 {
				t.Errorf("another member's keys changed: %d", n)
			}
			current, err := s.UserByID(ctx, alice.ID)
			if err != nil || current.PasswordHash != "replacement-hash" {
				t.Fatalf("password not changed (%v)", err)
			}
		})
	}
}

// A reset that fails at any step, including revoking keys, changes nothing:
// the password, sessions, reset link and keys all stay as they were.
func TestFailedResetKeepsKeysAndEverythingElse(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"users", "sessions", "auth_tokens", "api_keys"} {
		for _, viaLink := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/link=%t", table, viaLink), func(t *testing.T) {
				t.Parallel()
				s, ctx := newTestStore(t)
				u := mustUser(t, s, ctx, "alice")
				seedStoreKey(t, s, ctx, u.ID, "widget")
				if err := s.CreateSession(ctx, "old-session", u.ID, time.Now().Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
				if err := s.CreateAuthToken(ctx, u.ID, TokenPasswordReset, "reset-hash", time.Now().Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
				event := "DELETE"
				if table == "users" {
					event = "UPDATE"
				}
				if _, err := s.db.ExecContext(ctx, fmt.Sprintf(`CREATE TRIGGER inject_fail BEFORE %s ON %s BEGIN SELECT RAISE(ABORT, 'injected failure'); END`, event, table)); err != nil {
					t.Fatal(err)
				}
				var err error
				if viaLink {
					_, err = s.ResetPassword(ctx, "reset-hash", "replacement-hash", time.Now())
				} else {
					err = s.ResetPasswordFor(ctx, u.ID, "replacement-hash")
				}
				if err == nil {
					t.Fatal("injected failure succeeded")
				}
				current, err := s.UserByID(ctx, u.ID)
				if err != nil || current.PasswordHash != u.PasswordHash {
					t.Fatal("failed reset changed the password")
				}
				if _, err := s.UserBySession(ctx, "old-session", time.Now()); err != nil {
					t.Fatalf("failed reset removed the session: %v", err)
				}
				if _, err := s.AuthTokenValid(ctx, "reset-hash", TokenPasswordReset, time.Now()); err != nil {
					t.Fatalf("failed reset spent the link: %v", err)
				}
				if n := keyCount(t, s, ctx, u.ID); n != 1 {
					t.Fatalf("failed reset revoked keys: %d left", n)
				}
			})
		}
	}
}

// A link that is unknown, spent or expired revokes nothing.
func TestRefusedResetLinkKeepsKeys(t *testing.T) {
	t.Parallel()
	s, ctx := newTestStore(t)
	u := mustUser(t, s, ctx, "alice")
	seedStoreKey(t, s, ctx, u.ID, "widget")
	if err := s.CreateAuthToken(ctx, u.ID, TokenPasswordReset, "expired-hash", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"", "nope", "expired-hash", "reset-hash' OR 1=1 --"} {
		if _, err := s.ResetPassword(ctx, hash, "replacement-hash", time.Now()); err == nil {
			t.Fatalf("link %q was accepted", hash)
		}
	}
	if n := keyCount(t, s, ctx, u.ID); n != 1 {
		t.Fatalf("a refused link revoked keys: %d left", n)
	}
}
