// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"strings"
	"testing"

	"github.com/airencracken/comfylib/join"
)

func loadSignup(t *testing.T, env map[string]string) (*Config, error) {
	t.Helper()
	t.Setenv("IMVAULT_DATA_DIR", t.TempDir())
	for _, key := range []string{"IMVAULT_SIGNUP_MODE", "IMVAULT_ALLOW_SIGNUP", "IMVAULT_INVITE_ONLY"} {
		t.Setenv(key, env[key])
	}
	return Load()
}

func TestSignupModeIsRead(t *testing.T) {
	for raw, want := range map[string]join.Mode{
		"open": join.ModeOpen, "requests": join.ModeRequests, "invite-only": join.ModeInviteOnly,
		"closed": join.ModeClosed, " Closed ": join.ModeClosed, "REQUESTS": join.ModeRequests,
	} {
		cfg, err := loadSignup(t, map[string]string{"IMVAULT_SIGNUP_MODE": raw,
			// The new variable wins over the old ones.
			"IMVAULT_ALLOW_SIGNUP": "true", "IMVAULT_INVITE_ONLY": "false"})
		if err != nil || cfg.SignupMode != want || len(cfg.LegacySignup) != 0 {
			t.Errorf("IMVAULT_SIGNUP_MODE=%q gave %v, %v, %v", raw, cfg, err, err)
		}
	}
}

func TestBadSignupModesAreRefused(t *testing.T) {
	for _, raw := range []string{"opn", "invite_only", "inviteonly", "public", "closed;", "\u202eopen", strings.Repeat("o", 4096), "open closed"} {
		_, err := loadSignup(t, map[string]string{"IMVAULT_SIGNUP_MODE": raw})
		if err == nil || !strings.Contains(err.Error(), "IMVAULT_SIGNUP_MODE") || !strings.Contains(err.Error(), "open, requests, invite-only or closed") {
			t.Errorf("IMVAULT_SIGNUP_MODE=%q: %v", raw, err)
		}
	}
}

// The old variables keep working when the new one is unset, and anything
// that meant closed is now invite-only.
func TestLegacySignupVariablesMapOntoModes(t *testing.T) {
	cases := []struct {
		allow, invite string
		want          join.Mode
		legacy        int
	}{
		{"", "", join.ModeInviteOnly, 0},
		{"true", "false", join.ModeOpen, 2},
		{"true", "true", join.ModeInviteOnly, 2},
		{"false", "false", join.ModeInviteOnly, 2},
		{"false", "true", join.ModeInviteOnly, 2},
		{"false", "", join.ModeInviteOnly, 1},
		{"", "false", join.ModeOpen, 1},
		{"1", "0", join.ModeOpen, 2},
	}
	for _, tc := range cases {
		cfg, err := loadSignup(t, map[string]string{"IMVAULT_ALLOW_SIGNUP": tc.allow, "IMVAULT_INVITE_ONLY": tc.invite})
		if err != nil || cfg.SignupMode != tc.want || len(cfg.LegacySignup) != tc.legacy {
			t.Errorf("allow=%q invite=%q: %v, legacy %v, %v; want %s", tc.allow, tc.invite, cfg.SignupMode, cfg.LegacySignup, err, tc.want)
		}
	}
}

// As a property over all four inputs: only both switches open is open, and
// the mapping never gives requests or closed.
func TestLegacySignupModeProperty(t *testing.T) {
	for _, allow := range []bool{false, true} {
		for _, invite := range []bool{false, true} {
			got := LegacySignupMode(allow, invite)
			if (got == join.ModeOpen) != (allow && !invite) || got == join.ModeClosed || got == join.ModeRequests || !got.AdmitsInvitations() {
				t.Errorf("LegacySignupMode(%v, %v) = %s", allow, invite, got)
			}
		}
	}
}
