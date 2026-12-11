// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"testing/quick"
	"time"

	"github.com/airencracken/comfylib/sharelink"
	"github.com/airencracken/comfylib/sharelink/sharelinktest"
	"github.com/airencracken/comfylib/token"

	"imvault/internal/models"
)

// albumLinkTestStore is a migrated store with accounts 1 and 2 and three
// albums, which the sharelink contract checks need.
func albumLinkTestStore(t *testing.T) (*Store, [3]sharelink.Item) {
	t.Helper()
	s, ctx := newTestStore(t)
	a := mustUser(t, s, ctx, "link-maker")
	b := mustUser(t, s, ctx, "link-other")
	if a.ID != sharelinktest.MemberA || b.ID != sharelinktest.MemberB {
		t.Fatalf("fixture: accounts are %d and %d", a.ID, b.ID)
	}
	var items [3]sharelink.Item
	for i := range items {
		album, err := s.CreateAlbum(ctx, a.ID, AlbumInput{Title: fmt.Sprintf("Album %d", i), Visibility: models.VisibilityMembers})
		if err != nil {
			t.Fatal(err)
		}
		items[i] = AlbumLinkItem(album.ID)
	}
	return s, items
}

// The album_links store keeps every promise comfylib's share links rely on,
// against the real migrated schema.
func TestAlbumLinkStoreContract(t *testing.T) {
	var items [3]sharelink.Item
	_, items = albumLinkTestStore(t)
	sharelinktest.CheckStore(t, sharelinktest.StoreSetup{
		Open: func(t *testing.T) sharelink.Store {
			s, _ := albumLinkTestStore(t)
			return s.AlbumLinks()
		},
		Items:   items,
		Include: []string{AlbumLinkDownload},
	})
}

func testLink(item sharelink.Item, member int64, created time.Time, lifetime time.Duration) sharelink.Link {
	minted := AlbumLinkScheme.New()
	return sharelink.Link{Item: item, Member: member, Key: minted.Key, Created: created, Expires: created.Add(lifetime)}
}

// What an album link cannot hold is refused before anything is stored.
func TestAlbumLinkStoreRefusesWhatAlbumsCannotHold(t *testing.T) {
	s, items := albumLinkTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	limits := AlbumLinkLimits(items[0])
	for name, link := range map[string]sharelink.Link{
		"another kind":    testLink(sharelink.Item{Kind: "story", ID: items[0].ID}, 1, now, time.Hour),
		"not a number":    testLink(sharelink.Item{Kind: AlbumLinkKind, ID: "x1"}, 1, now, time.Hour),
		"zero":            testLink(sharelink.Item{Kind: AlbumLinkKind, ID: "0"}, 1, now, time.Hour),
		"leading zero":    testLink(sharelink.Item{Kind: AlbumLinkKind, ID: "0" + items[0].ID}, 1, now, time.Hour),
		"signed":          testLink(sharelink.Item{Kind: AlbumLinkKind, ID: "+" + items[0].ID}, 1, now, time.Hour),
		"negative":        testLink(sharelink.Item{Kind: AlbumLinkKind, ID: "-" + items[0].ID}, 1, now, time.Hour),
		"over a year":     testLink(items[0], 1, now, 366*24*time.Hour),
		"already expired": testLink(items[0], 1, now, 0),
		"unknown album":   testLink(AlbumLinkItem(99999), 1, now, time.Hour),
		"unknown member":  testLink(items[0], 99999, now, time.Hour),
		"other include": func() sharelink.Link {
			l := testLink(items[0], 1, now, time.Hour)
			l.Include = []string{"h1"}
			return l
		}(),
		"download twice": func() sharelink.Link {
			l := testLink(items[0], 1, now, time.Hour)
			l.Include = []string{"download", "download"}
			return l
		}(),
		"download and other": func() sharelink.Link {
			l := testLink(items[0], 1, now, time.Hour)
			l.Include = []string{"download", "x"}
			return l
		}(),
	} {
		if _, err := s.AlbumLinks().Create(ctx, link, limits); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	if links, err := s.AlbumLinks().List(ctx, sharelink.Filter{}); err != nil || len(links) != 0 {
		t.Fatalf("refused links were stored: %d, %v", len(links), err)
	}
	// A filter for another kind of item selects nothing rather than failing.
	if _, err := s.AlbumLinks().Create(ctx, testLink(items[0], 1, now, time.Hour), limits); err != nil {
		t.Fatal(err)
	}
	if links, err := s.AlbumLinks().List(ctx, sharelink.Filter{Item: sharelink.Item{Kind: "story", ID: items[0].ID}}); err != nil || len(links) != 0 {
		t.Fatalf("a story filter listed album links: %d, %v", len(links), err)
	}
}

// Album ids and sharelink items convert both ways, and nothing but a plain
// positive decimal id names an album.
func TestAlbumLinkItemRoundTrip(t *testing.T) {
	roundTrip := func(id int64) bool {
		if id <= 0 {
			_, ok := AlbumLinkAlbum(sharelink.Item{Kind: AlbumLinkKind, ID: strconv.FormatInt(id, 10)})
			return !ok
		}
		item := AlbumLinkItem(id)
		back, ok := AlbumLinkAlbum(item)
		return ok && back == id && sharelink.ValidItem(item)
	}
	if err := quick.Check(roundTrip, &quick.Config{MaxCount: 2000}); err != nil {
		t.Fatal(err)
	}
	anyText := func(kind, id string) bool {
		got, ok := AlbumLinkAlbum(sharelink.Item{Kind: kind, ID: id})
		if !ok {
			return true
		}
		return kind == AlbumLinkKind && got > 0 && strconv.FormatInt(got, 10) == id
	}
	if err := quick.Check(anyText, &quick.Config{MaxCount: 5000}); err != nil {
		t.Fatal(err)
	}
}

// Imvault 0.32.0 minted codes with token.NewPrefixed("shr") and stored
// token.Hash of the whole code. Such a row, written exactly as 0.32.0 wrote
// it, resolves through comfylib's share links unchanged.
func TestLinksMadeBy0320StillResolve(t *testing.T) {
	s, items := albumLinkTestStore(t)
	ctx := context.Background()
	albumID, _ := AlbumLinkAlbum(items[0])
	old := token.NewPrefixed("shr")
	now := time.Now().Unix()
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO album_links
		(album_id, created_by, prefix, code_hash, label, created_at, expires_at, allow_download) VALUES (?, ?, ?, ?, ?, ?, ?, 1)`,
		albumID, 1, old.Prefix, token.Hash(old.Full), "from 0.32.0", now-60, now+3600); err != nil {
		t.Fatal(err)
	}
	links, err := sharelink.New(sharelink.Config{Scheme: AlbumLinkScheme, Store: s.AlbumLinks(),
		Enabled: s.ShareLinksEnabled, Available: s.AlbumLinkAvailable, Limits: AlbumLinkLimits})
	if err != nil {
		t.Fatal(err)
	}
	link, err := links.Resolve(ctx, old.Full)
	if err != nil {
		t.Fatalf("a 0.32.0 link does not resolve: %v", err)
	}
	if link.Item != items[0] || link.Member != 1 || link.Note != "from 0.32.0" || !AlbumLinkAllowsDownload(link) ||
		link.Prefix != old.Prefix || link.Digest != old.Hash {
		t.Fatalf("resolved %+v", link)
	}
	// The same code with one character changed does not.
	forged := old.Full[:len(old.Full)-1] + string("ab"[old.Full[len(old.Full)-1]&1])
	if forged != old.Full {
		if _, err := links.Resolve(ctx, forged); !errors.Is(err, sharelink.ErrUnavailable) {
			t.Fatalf("a forged 0.32.0 code resolved: %v", err)
		}
	}
}

// Disabling an account revokes its working links in the same transaction as
// the change, and leaves everyone else's alone. A refused change revokes
// nothing.
func TestDisablingAMemberRevokesTheirLinks(t *testing.T) {
	s, items := albumLinkTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	limits := AlbumLinkLimits(items[0])
	mine, err := s.AlbumLinks().Create(ctx, testLink(items[0], 1, now, time.Hour), limits)
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := s.AlbumLinks().Create(ctx, testLink(items[1], 2, now, time.Hour), limits)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserDisabled(ctx, 1, true); err != nil {
		t.Fatal(err)
	}
	if got, err := s.AlbumLinks().Lookup(ctx, mine.Key); err != nil || got.Revoked.IsZero() {
		t.Fatalf("a disabled member's link was not revoked: %+v, %v", got, err)
	}
	if got, err := s.AlbumLinks().Lookup(ctx, theirs.Key); err != nil || !got.Revoked.IsZero() {
		t.Fatalf("another member's link was revoked: %+v, %v", got, err)
	}
	// Enabling the account again does not bring the link back.
	if err := s.SetUserDisabled(ctx, 1, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.AlbumLinks().Lookup(ctx, mine.Key); got.Revoked.IsZero() {
		t.Fatal("enabling the account restored its revoked link")
	}

	// The last administrator cannot be disabled, and the refusal rolls the
	// revocation back with it.
	admin, err := s.CreateUser(ctx, NewUser{Username: "only-admin", Email: "only-admin@example.com", PasswordHash: "hash", Role: models.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	adminLink, err := s.AlbumLinks().Create(ctx, testLink(items[2], admin.ID, now, time.Hour), limits)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserDisabled(ctx, admin.ID, true); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("disabling the last administrator: %v", err)
	}
	if got, _ := s.AlbumLinks().Lookup(ctx, adminLink.Key); !got.Revoked.IsZero() {
		t.Fatal("a refused disable revoked the account's links")
	}
	// Removing an account removes its links.
	if err := s.DeleteUser(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AlbumLinks().Lookup(ctx, theirs.Key); !errors.Is(err, sharelink.ErrNotFound) {
		t.Fatalf("a removed member's link is still stored: %v", err)
	}
}

// A link is available while its album exists and its creator is enabled and
// still administers the album.
func TestAlbumLinkAvailability(t *testing.T) {
	s, items := albumLinkTestStore(t)
	ctx := context.Background()
	check := func(name string, link sharelink.Link, want bool) {
		t.Helper()
		got, err := s.AlbumLinkAvailable(ctx, link)
		if err != nil || got != want {
			t.Errorf("%s: available = %v, %v; want %v", name, got, err, want)
		}
	}
	check("owner", sharelink.Link{Item: items[0], Member: 1}, true)
	check("another member", sharelink.Link{Item: items[0], Member: 2}, false)
	check("unknown album", sharelink.Link{Item: AlbumLinkItem(99999), Member: 1}, false)
	check("another kind", sharelink.Link{Item: sharelink.Item{Kind: "story", ID: items[0].ID}, Member: 1}, false)
	if err := s.SetUserRole(ctx, 2, models.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	check("an administrator", sharelink.Link{Item: items[0], Member: 2}, true)
	if _, err := s.DB().ExecContext(ctx, `UPDATE users SET disabled = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	check("disabled owner", sharelink.Link{Item: items[0], Member: 1}, false)
}

// The owner's switch is on until turned off, survives clearing the other
// settings, and reads anything unreadable as off.
func TestShareLinksSwitchIsStoredWithTheSettings(t *testing.T) {
	s, ctx := newTestStore(t)
	if on, err := s.ShareLinksEnabled(ctx); err != nil || !on {
		t.Fatalf("a new instance has share links %v, %v", on, err)
	}
	if err := s.SetShareLinksEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	if on, err := s.ShareLinksEnabled(ctx); err != nil || on {
		t.Fatalf("after turning them off: %v, %v", on, err)
	}
	if _, err := s.ClearSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if on, _ := s.ShareLinksEnabled(ctx); on {
		t.Fatal("clearing the settings turned share links back on")
	}
	if err := s.SetShareLinksEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	if on, _ := s.ShareLinksEnabled(ctx); !on {
		t.Fatal("share links did not turn back on")
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE settings SET value = 'maybe' WHERE key = ?`, models.SettingShareLinks); err != nil {
		t.Fatal(err)
	}
	if on, err := s.ShareLinksEnabled(ctx); err != nil || on {
		t.Fatalf("an unreadable switch reads %v, %v; want off", on, err)
	}
}

// Account recovery, by reset link or by the set-password command, revokes the
// member's working share links with the old password; a member changing their
// own password keeps them. Nobody else's links change.
func TestResetsRevokeShareLinksAndChangesKeepThem(t *testing.T) {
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
			s, items := albumLinkTestStore(t)
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Second)
			limits := AlbumLinkLimits(items[0])
			mine, err := s.AlbumLinks().Create(ctx, testLink(items[0], 1, now, time.Hour), limits)
			if err != nil {
				t.Fatal(err)
			}
			theirs, err := s.AlbumLinks().Create(ctx, testLink(items[1], 2, now, time.Hour), limits)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.CreateAuthToken(ctx, 1, TokenPasswordReset, "reset-hash", time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			if err := tc.apply(s, ctx, 1); err != nil {
				t.Fatal(err)
			}
			if got, _ := s.AlbumLinks().Lookup(ctx, mine.Key); got.Revoked.IsZero() == tc.revokes {
				t.Errorf("the member's link revoked = %v, want %v", !got.Revoked.IsZero(), tc.revokes)
			}
			if got, _ := s.AlbumLinks().Lookup(ctx, theirs.Key); !got.Revoked.IsZero() {
				t.Error("another member's link was revoked")
			}
		})
	}
}

// A reset that fails after the links were revoked rolls the revocation back
// with the password: the links and the old password stand together.
func TestFailedResetKeepsShareLinks(t *testing.T) {
	s, items := albumLinkTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	link, err := s.AlbumLinks().Create(ctx, testLink(items[0], 1, now, time.Hour), AlbumLinkLimits(items[0]))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAuthToken(ctx, 1, TokenPasswordReset, "reset-hash", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Revoking API keys comes after the links; make it fail.
	if _, err := s.DB().ExecContext(ctx, `CREATE TRIGGER fail_key_revoke BEFORE DELETE ON api_keys
		BEGIN SELECT RAISE(ABORT, 'refused for the test'); END`); err != nil {
		t.Fatal(err)
	}
	seedStoreKey(t, s, ctx, 1, "widget")
	if _, err := s.ResetPassword(ctx, "reset-hash", "replacement-hash", time.Now()); err == nil {
		t.Fatal("the reset went through despite the refusal")
	}
	if got, _ := s.AlbumLinks().Lookup(ctx, link.Key); !got.Revoked.IsZero() {
		t.Fatal("a failed reset revoked the member's link")
	}
	user, err := s.UserByID(ctx, 1)
	if err != nil || user.PasswordHash == "replacement-hash" {
		t.Fatalf("a failed reset changed the password (%v)", err)
	}
}
