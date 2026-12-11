// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/airencracken/comfylib/join"

	"imvault/internal/apikeys"
	"imvault/internal/invites"
	"imvault/internal/models"
)

// pendingAccount makes a request to join through the store.
func pendingAccount(t *testing.T, s *Store, ctx context.Context, username string) join.Request {
	t.Helper()
	r, err := s.JoinRequests(0).Create(ctx, join.NewAccount{
		Username: username, PasswordHash: "$2a$10$abcdefghijklmnopqrstuuabcdefghijklmnopqrstuvwxyz01234",
		Message: "hi", Via: "form", Requested: time.Now(), Nonce: join.NewNonce(),
	}, 50)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A pending account is left out of every active-member query.
func TestPendingAccountsAreExcludedFromMemberQueries(t *testing.T) {
	s, ctx := newTestStore(t)
	boss := mustUser(t, s, ctx, "boss")
	if err := s.SetUserRole(ctx, boss.ID, models.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	r := pendingAccount(t, s, ctx, "waiter")

	if n, err := s.CountUsers(ctx); err != nil || n != 1 {
		t.Errorf("CountUsers = %d, %v", n, err)
	}
	if list, total, err := s.ListUsers(ctx, 50, 0); err != nil || total != 1 || len(list) != 1 || list[0].ID != boss.ID {
		t.Errorf("ListUsers = %v, %d, %v", list, total, err)
	}
	if n, err := s.CountAdmins(ctx); err != nil || n != 1 {
		t.Errorf("CountAdmins = %d, %v", n, err)
	}
	if stats, err := s.Stats(ctx); err != nil || stats.Users != 1 {
		t.Errorf("Stats = %+v, %v", stats, err)
	}
	if _, err := s.MemberByID(ctx, r.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("MemberByID = %v", err)
	}
	if _, err := s.MemberProfile(ctx, r.ID); err == nil {
		t.Error("a pending account has a member profile")
	}
	if u, err := s.UserByID(ctx, r.ID); err != nil || !u.Pending || u.Active() {
		t.Errorf("UserByID does not mark the account pending: %+v, %v", u, err)
	}
	metrics, err := s.Metrics(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range metrics {
		if m.Label == "Members" && m.Value != 1 {
			t.Errorf("the Members metric counts pending accounts: %+v", m)
		}
	}

	// No credential can be made for it.
	if err := s.CreateSession(ctx, "h", r.ID, time.Now().Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Errorf("CreateSession = %v", err)
	}
	gen := apikeys.Generate()
	if _, err := s.CreateAPIKey(ctx, r.ID, "k", gen.Prefix, gen.Hash, nil, apikeys.Scopes.All()); !errors.Is(err, ErrNotFound) {
		t.Errorf("CreateAPIKey = %v", err)
	}
	if err := s.CreateAuthToken(ctx, r.ID, TokenPasswordReset, "t", time.Now().Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Errorf("CreateAuthToken = %v", err)
	}
	inv := invites.Generate()
	if _, err := s.CreateInvite(ctx, r.ID, "x", inv.Prefix, inv.Hash, 1, nil); err == nil {
		t.Error("a pending account made an invitation")
	}

	// No administrator control raises or changes it.
	for name, err := range map[string]error{
		"role":    s.SetUserRole(ctx, r.ID, models.RoleAdmin),
		"invite":  s.SetUserInvitePermission(ctx, r.ID, true),
		"disable": s.SetUserDisabled(ctx, r.ID, true),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s on a pending account = %v", name, err)
		}
	}
	if u, err := s.UserByID(ctx, r.ID); err != nil || u.Role != models.RoleMember || u.CanInvite || u.Disabled {
		t.Fatalf("a refused control changed the account: %+v, %v", u, err)
	}
	// And the database refuses it directly too.
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET role = 'admin' WHERE id = ?`, r.ID); err == nil {
		t.Error("the database let a pending account become an administrator")
	}
	// A session planted by bypassing the guard is not honoured.
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER sessions_refuse_pending`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES ('planted', ?, 1, ?)`, r.ID, time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UserBySession(ctx, "planted", time.Now()); err == nil {
		t.Error("a planted session for a pending account signed it in")
	}
}

func TestJoinLimitsAreStoredAtomically(t *testing.T) {
	s, ctx := newTestStore(t)
	if l, err := s.JoinLimits(ctx); err != nil || l != join.DefaultLimits() {
		t.Fatalf("default limits = %+v, %v", l, err)
	}
	for _, bad := range []join.Limits{{Waiting: 0, PerHour: 5}, {Waiting: 1001, PerHour: 5}, {Waiting: 50, PerHour: 0}, {Waiting: 50, PerHour: 61}} {
		if err := s.SetJoinLimits(ctx, bad); !errors.Is(err, join.ErrLimits) {
			t.Errorf("SetJoinLimits(%+v) = %v", bad, err)
		}
	}
	if err := s.SetJoinLimits(ctx, join.Limits{Waiting: 7, PerHour: 3}); err != nil {
		t.Fatal(err)
	}
	// A failure on the second write keeps the first.
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_limits BEFORE UPDATE ON settings WHEN NEW.key = 'join_hourly_limit' BEGIN SELECT RAISE(ABORT, 'write failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetJoinLimits(ctx, join.Limits{Waiting: 9, PerHour: 9}); err == nil {
		t.Fatal("a failed write was reported as saved")
	}
	if l, err := s.JoinLimits(ctx); err != nil || l != (join.Limits{Waiting: 7, PerHour: 3}) {
		t.Fatalf("a failed write left %+v, %v", l, err)
	}
	// A corrupted stored value is an error, not a silent default.
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER fail_limits`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = 'lots' WHERE key = 'join_waiting_limit'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.JoinLimits(ctx); err == nil {
		t.Error("a corrupted limit was read")
	}
}

// Concurrent requests for one username leave exactly one account, and
// concurrent approve and decline exactly one outcome.
func TestJoinRequestsAreAtomicUnderConcurrency(t *testing.T) {
	s, ctx := newTestStore(t)
	boss := mustUser(t, s, ctx, "boss")
	store := s.JoinRequests(0)
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.Create(ctx, join.NewAccount{Username: "racer", PasswordHash: "x", Via: "form", Requested: time.Now(), Nonce: join.NewNonce()}, 50)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	won := 0
	for err := range results {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, join.ErrTaken):
			t.Errorf("a losing create failed with %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d creates won", won)
	}
	list, err := store.List(ctx, time.Now().Add(-time.Hour))
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}
	key := list[0].Key()
	var approved, removed bool
	wg.Add(2)
	go func() {
		defer wg.Done()
		approved, _ = store.Approve(ctx, key, boss.ID, time.Now(), time.Now().Add(-time.Hour))
	}()
	go func() {
		defer wg.Done()
		removed, _ = store.Remove(ctx, key)
	}()
	wg.Wait()
	if approved == removed {
		t.Fatalf("approve %v and remove %v", approved, removed)
	}
}
