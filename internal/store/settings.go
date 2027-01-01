// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/airencracken/comfylib/join"
	"github.com/airencracken/comfylib/ui"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"imvault/internal/closer"
	"imvault/internal/models"
)

// resolveSignupMode applies a stored sign-up mode. Only a mode this release
// knows is used; anything else falls back to the configuration rather than
// guessing, as the other settings do.
func resolveSignupMode(stored map[string]string, resolved *models.Settings, sources map[string]bool) {
	raw, ok := stored[models.SettingSignupMode]
	if !ok {
		return
	}
	if mode, err := join.ParseMode(raw, ""); err == nil {
		resolved.SignupMode = mode
		sources[models.SettingSignupMode] = true
	}
}

// LoadSettings resolves the instance policy from stored values, falling back to
// the supplied defaults for anything an administrator has not set.
//
// The second return value lists the keys that are explicitly stored, so the
// admin page can say where each value is coming from rather than leaving an
// operator to guess whether the environment or the interface is in charge.
func (s *Store) LoadSettings(ctx context.Context, defaults models.Settings) (models.Settings, map[string]bool, error) {
	stored := map[string]string{}

	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return defaults, nil, fmt.Errorf("load settings: %w", err)
	}
	defer closer.Discard(rows)

	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return defaults, nil, fmt.Errorf("scan setting: %w", err)
		}
		stored[key] = value
	}
	if err := rows.Err(); err != nil {
		return defaults, nil, fmt.Errorf("iterate settings: %w", err)
	}

	resolved := defaults
	sources := map[string]bool{}

	if parsed, err := strconv.ParseBool(stored[models.SettingAllowAnonymousUploads]); err == nil {
		resolved.AllowAnonymousUploads = parsed
		sources[models.SettingAllowAnonymousUploads] = true
	}
	resolveSignupMode(stored, &resolved, sources)
	if raw, ok := stored[models.SettingAnonymousTTLSeconds]; ok {
		if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil && seconds > 0 {
			resolved.AnonymousTTL = time.Duration(seconds) * time.Second
			sources[models.SettingAnonymousTTLSeconds] = true
		}
	}
	if raw, ok := stored[models.SettingMaxTotalBytes]; ok {
		if bytes, err := strconv.ParseInt(raw, 10, 64); err == nil && bytes >= 0 {
			resolved.MaxTotalBytes = bytes
			sources[models.SettingMaxTotalBytes] = true
		}
	}
	if raw, ok := stored[models.SettingDefaultVisibility]; ok {
		if visibility := models.ParseVisibility(raw); visibility.Valid() {
			resolved.DefaultVisibility = visibility
			sources[models.SettingDefaultVisibility] = true
		}
	}

	return resolved, sources, nil
}

// LoadBranding resolves public-facing identity from stored overrides and the
// supplied configuration defaults.
func (s *Store) LoadBranding(ctx context.Context, defaults models.Branding) (models.Branding, map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key IN (?, ?, ?, ?, ?, ?, ?, ?)`,
		models.SettingSiteName, models.SettingSourceURL, models.SettingWelcomeTitle, models.SettingWelcomeText, models.SettingHouseRules, models.SettingOwnerContact, models.SettingShowVersion, models.SettingPalette)
	if err != nil {
		return defaults, nil, fmt.Errorf("load branding: %w", err)
	}
	defer closer.Discard(rows)
	values := map[string]string{}
	stored := map[string]bool{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return defaults, nil, err
		}
		values[key] = value
		stored[key] = true
	}
	if err := rows.Err(); err != nil {
		return defaults, nil, err
	}
	resolved := resolveBranding(defaults, values, stored)
	resolved.ShowVersion, err = showVersionSetting(values, defaults.ShowVersion)
	if err != nil {
		return defaults, nil, fmt.Errorf("load show_version: %w", err)
	}
	return resolved, stored, nil
}

// resolveBranding lays stored text values over the configuration defaults.
func resolveBranding(defaults models.Branding, values map[string]string, stored map[string]bool) models.Branding {
	resolved := defaults
	if stored[models.SettingSiteName] && strings.TrimSpace(values[models.SettingSiteName]) != "" {
		resolved.SiteName = values[models.SettingSiteName]
	}
	if stored[models.SettingSourceURL] {
		resolved.SourceURL = values[models.SettingSourceURL]
	}
	if stored[models.SettingWelcomeTitle] && strings.TrimSpace(values[models.SettingWelcomeTitle]) != "" {
		resolved.WelcomeTitle = values[models.SettingWelcomeTitle]
	}
	if stored[models.SettingWelcomeText] && strings.TrimSpace(values[models.SettingWelcomeText]) != "" {
		resolved.WelcomeText = values[models.SettingWelcomeText]
	}
	if stored[models.SettingHouseRules] {
		resolved.HouseRules = values[models.SettingHouseRules]
	}
	if stored[models.SettingOwnerContact] {
		resolved.OwnerContact = values[models.SettingOwnerContact]
	}
	// An unknown stored name falls back to the default rather than failing
	// every page.
	if palette, err := ui.ParsePalette(values[models.SettingPalette]); err == nil {
		resolved.Palette = string(palette)
	}
	return resolved
}

func showVersionSetting(values map[string]string, fallback bool) (bool, error) {
	if value, exists := values[models.SettingShowVersion]; exists {
		return strconv.ParseBool(value)
	}
	return fallback, nil
}

// SaveSettings stores the policy, replacing whatever was there.
func (s *Store) SaveSettings(ctx context.Context, settings models.Settings) error {
	return s.saveSettings(ctx, settings, nil)
}

// SaveSettingsWithBranding saves site policy and public identity in one
// transaction.
func (s *Store) SaveSettingsWithBranding(ctx context.Context, settings models.Settings, branding models.Branding) error {
	if err := ValidateBranding(branding); err != nil {
		return err
	}
	return s.saveSettings(ctx, settings, &branding)
}

func (s *Store) saveSettings(ctx context.Context, settings models.Settings, branding *models.Branding) error {
	if settings.AnonymousTTL <= 0 {
		return errors.New("store: the anonymous retention window must be positive")
	}
	if !settings.DefaultVisibility.Valid() {
		return fmt.Errorf("store: %q is not a visibility level", settings.DefaultVisibility)
	}
	if !settings.SignupMode.Valid() {
		return fmt.Errorf("store: %q is not a sign-up mode", settings.SignupMode)
	}

	return s.withTx(ctx, func(tx *sql.Tx) error {
		values := map[string]string{
			models.SettingSignupMode:            string(settings.SignupMode),
			models.SettingAllowAnonymousUploads: strconv.FormatBool(settings.AllowAnonymousUploads),
			models.SettingAnonymousTTLSeconds:   strconv.FormatInt(int64(settings.AnonymousTTL/time.Second), 10),
			models.SettingDefaultVisibility:     string(settings.DefaultVisibility),
			models.SettingMaxTotalBytes:         strconv.FormatInt(settings.MaxTotalBytes, 10),
		}
		if branding != nil {
			values[models.SettingSiteName] = strings.TrimSpace(branding.SiteName)
			values[models.SettingSourceURL] = strings.TrimSpace(branding.SourceURL)
			values[models.SettingWelcomeTitle] = strings.TrimSpace(branding.WelcomeTitle)
			values[models.SettingWelcomeText] = strings.TrimSpace(branding.WelcomeText)
			values[models.SettingHouseRules] = strings.TrimSpace(branding.HouseRules)
			values[models.SettingOwnerContact] = strings.TrimSpace(branding.OwnerContact)
			values[models.SettingShowVersion] = strconv.FormatBool(branding.ShowVersion)
			values[models.SettingPalette] = branding.Palette
		}
		for key, value := range values {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
				ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
				key, value, nowUnix())
			if err != nil {
				return fmt.Errorf("save setting %s: %w", key, err)
			}
		}
		return nil
	})
}

// ValidateBranding checks the public text values before they are stored.
func ValidateBranding(branding models.Branding) error {
	checks := []struct {
		name      string
		value     string
		max       int
		multiline bool
	}{{"site name", branding.SiteName, 80, false}, {"welcome title", branding.WelcomeTitle, 120, false}, {"welcome text", branding.WelcomeText, 2000, true}, {"house rules", branding.HouseRules, 10000, true}, {"owner contact", branding.OwnerContact, 1000, true}}
	for _, check := range checks {
		if err := validateBrandingText(check.name, check.value, check.max, check.multiline); err != nil {
			return err
		}
	}
	if branding.Palette != "" {
		if _, err := ui.ParsePalette(branding.Palette); err != nil {
			return errors.New("choose a palette from the list")
		}
	}
	return validateBrandingSourceURL(branding.SourceURL)
}

func validateBrandingText(name, value string, max int, multiline bool) error {
	if utf8.RuneCountInString(value) > max {
		return fmt.Errorf("%s must be no longer than %d characters", name, max)
	}
	for _, r := range value {
		allowedLineBreak := multiline && (r == '\n' || r == '\r' || r == '\t')
		if unicode.IsControl(r) && !allowedLineBreak {
			return fmt.Errorf("%s contains an unsupported control character", name)
		}
	}
	return nil
}

func validateBrandingSourceURL(value string) error {
	if len(value) > 512 {
		return errors.New("source link must be no longer than 512 characters")
	}
	if value == "" {
		return nil
	}
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return errors.New("source link must be blank or an HTTP(S) URL")
	}
	return nil
}

// ClearSettings removes every stored override, so the configuration applies
// again. It is the way back to an environment-driven instance. The switches for
// share links, joining by them and photo search and the limits on requests to join have no
// configuration behind them, so they stay: clearing must not bring back what an
// administrator turned off, or raise a limit an administrator lowered.
func (s *Store) ClearSettings(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key NOT IN (?, ?, ?, ?, ?)`,
		models.SettingShareLinks, models.SettingLinkPlaces, models.SettingPhotoSearch, models.SettingJoinWaiting, models.SettingJoinPerHour)
	if err != nil {
		return 0, fmt.Errorf("clear settings: %w", err)
	}
	return res.RowsAffected()
}

// ApplyAnonymousRetention rewrites the deadline on existing anonymous uploads
// to match a new window, and reports how many it touched.
//
// Deadlines are fixed when an upload is stored, so without this a shortened
// window would only affect uploads made after the change, and a response to
// abuse would not take effect until the old deadlines passed.
//
// The deadline stays relative to when each file was uploaded, so the rule is
// the same for everything: an anonymous upload lives for the window, counted
// from when it arrived. Anything older than a newly shortened window therefore
// becomes collectable immediately.
func (s *Store) ApplyAnonymousRetention(ctx context.Context, window time.Duration) (int64, error) {
	seconds := int64(window / time.Second)

	res, err := s.db.ExecContext(ctx, `
		UPDATE files SET expires_at = created_at + ?
		WHERE user_id IS NULL
		  AND (expires_at IS NULL OR expires_at <> created_at + ?)`,
		seconds, seconds)
	if err != nil {
		return 0, fmt.Errorf("apply retention: %w", err)
	}
	return res.RowsAffected()
}

// ShareLinksEnabled reports the owner's switch for album share links. Links
// are on unless an administrator turned them off.
func (s *Store) ShareLinksEnabled(ctx context.Context) (bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, models.SettingShareLinks).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read share link setting: %w", err)
	}
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		// Anything unreadable keeps links off rather than exposing albums.
		return false, nil
	}
	return enabled, nil
}

// SetShareLinksEnabled stores the owner's switch for album share links.
func (s *Store) SetShareLinksEnabled(ctx context.Context, enabled bool) error {
	return s.setSwitch(ctx, models.SettingShareLinks, enabled)
}

// LinkPlacesEnabled reports the administrators' switch for share links that
// let people join straight away. It is off unless one turned it on.
func (s *Store) LinkPlacesEnabled(ctx context.Context) (bool, error) {
	return linkPlacesEnabled(ctx, s.db)
}

func linkPlacesEnabled(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (bool, error) {
	var on bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM settings WHERE key = ? AND value = 'true')`, models.SettingLinkPlaces).Scan(&on); err != nil {
		return false, fmt.Errorf("read the joining by link setting: %w", err)
	}
	return on, nil
}

// SetLinkPlaces stores that switch.
func (s *Store) SetLinkPlaces(ctx context.Context, enabled bool) error {
	return s.setSwitch(ctx, models.SettingLinkPlaces, enabled)
}

func (s *Store) setSwitch(ctx context.Context, key string, enabled bool) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, strconv.FormatBool(enabled), nowUnix())
	if err != nil {
		return fmt.Errorf("save %s: %w", key, err)
	}
	return nil
}

// JoinLimits returns the administrators' limits on requests to join, or the
// defaults for any not set. A stored value the parser refuses is reported as
// an error rather than replaced, so a damaged row cannot quietly lift a
// limit.
func (s *Store) JoinLimits(ctx context.Context) (join.Limits, error) {
	values := map[string]string{}
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key IN (?, ?)`,
		models.SettingJoinWaiting, models.SettingJoinPerHour)
	if err != nil {
		return join.Limits{}, fmt.Errorf("read join limits: %w", err)
	}
	defer closer.Discard(rows)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return join.Limits{}, fmt.Errorf("scan join limit: %w", err)
		}
		values[key] = value
	}
	if err := rows.Err(); err != nil {
		return join.Limits{}, fmt.Errorf("read join limits: %w", err)
	}
	limits, err := join.ParseLimits(values[models.SettingJoinWaiting], values[models.SettingJoinPerHour])
	if err != nil {
		return join.Limits{}, fmt.Errorf("stored join limits: %w", err)
	}
	return limits, nil
}

// SetJoinLimits stores both limits on requests to join in one transaction.
func (s *Store) SetJoinLimits(ctx context.Context, limits join.Limits) error {
	if !limits.Valid() {
		return join.ErrLimits
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		for key, value := range map[string]int{models.SettingJoinWaiting: limits.Waiting, models.SettingJoinPerHour: limits.PerHour} {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
				ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
				key, strconv.Itoa(value), nowUnix()); err != nil {
				return fmt.Errorf("save %s: %w", key, err)
			}
		}
		return nil
	})
}
