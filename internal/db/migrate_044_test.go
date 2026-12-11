// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const joinMigration = "044_join_requests.sql"

// storedSwitch is one of the old settings rows: absent, or a value.
type storedSwitch struct {
	present bool
	value   string
}

// preJoinTemplate builds one database migrated up to just before 044, so
// each case copies it instead of running 43 migrations again.
func preJoinTemplate(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "template.db")
	if err := buildDatabaseBefore(t, path, joinMigration).Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// migrateSwitches stores the two old switches in a 0.33 database, upgrades
// it and returns the signup_mode row, or "" when none was written.
func migrateSwitches(t *testing.T, template string, allow, invite storedSwitch) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "old.db")
	body, err := os.ReadFile(template)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	for key, s := range map[string]storedSwitch{"allow_signup": allow, "invite_only": invite} {
		if s.present {
			if _, err := raw.Exec(`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, 1)`, key, s.value); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var leftover int
	if err := db.QueryRow(`SELECT COUNT(*) FROM settings WHERE key IN ('allow_signup', 'invite_only')`).Scan(&leftover); err != nil || leftover != 0 {
		t.Fatalf("the old switches survived: %d, %v", leftover, err)
	}
	var mode string
	err = db.QueryRow(`SELECT value FROM settings WHERE key = 'signup_mode'`).Scan(&mode)
	if err == sql.ErrNoRows {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return mode
}

// oldMode is what 0.33 enforced: each stored switch that strconv.ParseBool
// reads, else the configuration's; closed when sign-up was off.
func oldMode(allow, invite storedSwitch, cfgAllow, cfgInvite bool) string {
	read := func(s storedSwitch, fallback bool) bool {
		if s.present {
			if v, err := strconv.ParseBool(s.value); err == nil {
				return v
			}
		}
		return fallback
	}
	switch {
	case !read(allow, cfgAllow):
		return "closed"
	case read(invite, cfgInvite):
		return "invite-only"
	}
	return "open"
}

// newMode is what the upgraded instance enforces: the stored mode, else the
// old variables' mapping.
func newMode(stored string, cfgAllow, cfgInvite bool) string {
	if stored != "" {
		return stored
	}
	if cfgAllow && !cfgInvite {
		return "open"
	}
	return "invite-only"
}

var switchValues = []storedSwitch{
	{}, {true, "true"}, {true, "false"}, {true, "1"}, {true, "0"}, {true, "t"}, {true, "F"}, {true, "TRUE"},
	{true, "False"}, {true, "yes"}, {true, ""}, {true, " true"}, {true, "tRUE"}, {true, "2"}, {true, "\u202etrue"},
}

// Every stored combination upgrades to a mode no more open than before:
// closed becomes invite-only, and nothing else changes when the stored
// switches decided the mode on their own.
func TestJoinMigrationMapsTheOldSwitches(t *testing.T) {
	t.Parallel()
	template := preJoinTemplate(t)
	for _, allow := range switchValues {
		for _, invite := range switchValues {
			t.Run(fmt.Sprintf("%v/%v", allow, invite), func(t *testing.T) {
				t.Parallel()
				stored := migrateSwitches(t, template, allow, invite)
				if stored != "" && stored != "open" && stored != "invite-only" {
					t.Fatalf("stored mode %q", stored)
				}
				for _, cfgAllow := range []bool{false, true} {
					for _, cfgInvite := range []bool{false, true} {
						before, after := oldMode(allow, invite, cfgAllow, cfgInvite), newMode(stored, cfgAllow, cfgInvite)
						if before == "closed" {
							before = "invite-only"
						}
						if after != before && after != "invite-only" {
							t.Errorf("config %v/%v: was %s, now %s: the upgrade opened the instance", cfgAllow, cfgInvite, before, after)
						}
					}
				}
				// When the stored switches decided alone, the upgrade keeps
				// exactly that answer.
				decided := oldMode(allow, invite, false, false) == oldMode(allow, invite, true, true) &&
					oldMode(allow, invite, false, true) == oldMode(allow, invite, true, false) &&
					oldMode(allow, invite, false, false) == oldMode(allow, invite, false, true)
				if decided {
					want := oldMode(allow, invite, false, false)
					if want == "closed" {
						want = "invite-only"
					}
					if stored != want {
						t.Errorf("stored %q, want %q", stored, want)
					}
				}
			})
		}
	}
}

// Random stored values, as a property: the migration never stores open
// unless both switches read as open.
func TestJoinMigrationOpensOnlyWhatWasOpen(t *testing.T) {
	t.Parallel()
	template := preJoinTemplate(t)
	rng := rand.New(rand.NewPCG(44, 44))
	alphabet := []string{"t", "r", "u", "e", "f", "a", "l", "s", "1", "0", "T", "F", " ", "x"}
	random := func() storedSwitch {
		switch rng.IntN(4) {
		case 0:
			return storedSwitch{}
		case 1:
			literals := []string{"1", "t", "T", "TRUE", "true", "True", "0", "f", "F", "FALSE", "false", "False"}
			return storedSwitch{true, literals[rng.IntN(len(literals))]}
		}
		var b strings.Builder
		for range rng.IntN(6) {
			b.WriteString(alphabet[rng.IntN(len(alphabet))])
		}
		return storedSwitch{true, b.String()}
	}
	for range 40 {
		allow, invite := random(), random()
		stored := migrateSwitches(t, template, allow, invite)
		// Open needs both switches to say so whatever the configuration.
		if (stored == "open") != (oldMode(allow, invite, false, true) == "open") {
			t.Errorf("%v/%v stored %q", allow, invite, stored)
		}
	}
}

func TestJoinMigrationColumnsAndTriggers(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "old.db")
	raw := buildDatabaseBefore(t, path, joinMigration)
	if _, err := raw.Exec(`INSERT INTO users (id, username, password_hash, created_at) VALUES (1, 'owner', 'x', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	// The existing account is an ordinary member with no record.
	var nonce, requested, approved sql.NullString
	var message, via string
	if err := db.QueryRow(`SELECT join_nonce, join_requested_at, join_message, join_via, join_approved_at FROM users WHERE id = 1`).
		Scan(&nonce, &requested, &message, &via, &approved); err != nil {
		t.Fatal(err)
	}
	if nonce.Valid || requested.Valid || message != "" || via != "" || approved.Valid {
		t.Fatalf("the existing account changed: %v %v %q %q %v", nonce, requested, message, via, approved)
	}
	var index int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'users_join_pending' AND sql LIKE '%WHERE join_nonce IS NOT NULL%'`).Scan(&index); err != nil || index != 1 {
		t.Fatalf("no partial index: %d, %v", index, err)
	}

	good := strings.Repeat("ab", 16)
	if _, err := db.Exec(`INSERT INTO users (id, username, password_hash, created_at, join_nonce, join_requested_at, join_message, join_via) VALUES (2, 'asker', 'x', 1, ?, 1, 'hi', 'form')`, good); err != nil {
		t.Fatal(err)
	}
	for name, statement := range map[string]string{
		"short nonce":        `UPDATE users SET join_nonce = 'abc' WHERE id = 2`,
		"uppercase nonce":    `UPDATE users SET join_nonce = '` + strings.Repeat("AB", 16) + `' WHERE id = 2`,
		"long message":       `UPDATE users SET join_message = '` + strings.Repeat("m", 501) + `' WHERE id = 2`,
		"bad via":            `UPDATE users SET join_via = 'Form!' WHERE id = 2`,
		"long via":           `UPDATE users SET join_via = '` + strings.Repeat("v", 33) + `' WHERE id = 2`,
		"pending admin":      `UPDATE users SET role = 'admin' WHERE id = 2`,
		"pending inviter":    `UPDATE users SET can_invite = 1 WHERE id = 2`,
		"admin made pending": `UPDATE users SET join_nonce = '` + good + `' WHERE id = 1`,
		"session":            `INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES ('s', 2, 1, 9999999999)`,
		"api key":            `INSERT INTO api_keys (user_id, name, prefix, key_hash, created_at) VALUES (2, 'k', 'pppppppppppp', 'h', 1)`,
		"auth token":         `INSERT INTO auth_tokens (token_hash, user_id, purpose, created_at, expires_at) VALUES ('t', 2, 'password_reset', 1, 9999999999)`,
		"privileged insert": `INSERT INTO users (username, password_hash, created_at, role, join_nonce, join_requested_at) VALUES ('sneak', 'x', 1, 'moderator', '` +
			strings.Repeat("cd", 16) + `', 1)`,
	} {
		if name == "admin made pending" {
			// An administrator cannot be made pending either.
			if _, err := db.Exec(`UPDATE users SET role = 'admin' WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(statement); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// The same inserts work for an ordinary member, so the refusals above
	// were the triggers and not a typo.
	for _, statement := range []string{
		`INSERT INTO api_keys (user_id, name, prefix, key_hash, created_at) VALUES (1, 'k', 'pppppppppppp', 'h', 1)`,
		`INSERT INTO auth_tokens (token_hash, user_id, purpose, created_at, expires_at) VALUES ('t', 1, 'password_reset', 1, 9999999999)`,
		`INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES ('s1', 1, 1, 9999999999)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Errorf("an ordinary member was refused: %v", err)
		}
	}
	// A message of exactly 500 characters, multibyte, fits.
	if _, err := db.Exec(`UPDATE users SET join_message = ? WHERE id = 2`, strings.Repeat("é", 500)); err != nil {
		t.Errorf("a 500-character message was refused: %v", err)
	}
	// Approval clears the nonce; the approver's deletion clears the link.
	if _, err := db.Exec(`UPDATE users SET join_nonce = NULL, join_approved_at = 2, join_approved_by = 1 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES ('s', 2, 1, 9999999999)`); err != nil {
		t.Fatalf("an approved member cannot hold a session: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM users WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	var approver sql.NullInt64
	if err := db.QueryRow(`SELECT join_approved_by FROM users WHERE id = 2`).Scan(&approver); err != nil || approver.Valid {
		t.Fatalf("a deleted approver is still named: %v, %v", approver, err)
	}
}

// A fresh install has the same schema as an upgraded one.
func TestJoinMigrationFreshInstallMatchesUpgrade(t *testing.T) {
	t.Parallel()
	schema := func(db *sql.DB) string {
		rows, err := db.Query(`SELECT type || ' ' || name || ' ' || COALESCE(sql, '') FROM sqlite_master
			WHERE name LIKE '%join%' OR name LIKE '%pending%' OR name = 'users' ORDER BY type, name`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return strings.Join(out, "\n")
	}
	fresh, err := Open(t.Context(), filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fresh.Close() }()
	path := filepath.Join(t.TempDir(), "old.db")
	raw := buildDatabaseBefore(t, path, joinMigration)
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upgraded.Close() }()
	a, b := schema(fresh), schema(upgraded)
	if a != b || !strings.Contains(a, "sessions_refuse_pending") || !strings.Contains(a, "users_join_pending") {
		t.Fatalf("fresh and upgraded schemas differ:\n%s\n---\n%s", a, b)
	}
	var mode int
	if err := fresh.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'signup_mode'`).Scan(&mode); err != nil || mode != 0 {
		t.Fatalf("a fresh install stored a sign-up mode: %d, %v", mode, err)
	}
}
