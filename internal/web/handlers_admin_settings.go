// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"github.com/airencracken/comfylib/admin"
	"github.com/airencracken/comfylib/autobackup"
	"github.com/airencracken/comfylib/join"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"imvault/internal/models"
	"imvault/internal/store"
)

// settingSource says where a value came from, so the admin page can be explicit
// about it rather than leaving an operator to guess whether the environment or
// the interface is in charge.
type settingSource struct {
	Values models.Settings
	// Stored marks the settings an administrator has set here. Anything else is
	// coming from the configuration.
	Stored         map[string]bool
	Branding       models.Branding
	BrandingStored map[string]bool
	// CustomMascot and CustomFavicon say whether brand images were uploaded.
	// They are read on every page, so they are cached with the rest rather
	// than queried per render.
	CustomMascot, CustomFavicon bool
}

// installSettings loads the policy at startup and keeps it in memory.
//
// The values are read on nearly every request — the navigation shows whether
// signup is open, uploads need the retention window — so they are cached and
// replaced when an administrator saves. Nothing else writes them, so the cache
// cannot go stale behind the server's back.
func (s *Server) installSettings(ctx context.Context) error {
	if err := s.reloadSettings(ctx); err != nil {
		return err
	}
	return nil
}

// reloadSettings refreshes the cache from the database and configuration.
func (s *Server) reloadSettings(ctx context.Context) error {
	values, stored, err := s.store.LoadSettings(ctx, s.configDefaults())
	if err != nil {
		return err
	}
	branding, brandingStored, err := s.store.LoadBranding(ctx, s.configBrandingDefaults())
	if err != nil {
		return err
	}
	mascot, favicon, err := s.store.BrandingAssetState(ctx)
	if err != nil {
		return err
	}
	s.settings.Store(&settingSource{
		Values: values, Stored: stored,
		Branding: branding, BrandingStored: brandingStored,
		CustomMascot: mascot, CustomFavicon: favicon,
	})
	return nil
}

func (s *Server) configBrandingDefaults() models.Branding {
	// The default name lives in the configuration, so there is one of it.
	name := s.cfg.Name
	return models.Branding{
		SiteName:     name,
		SourceURL:    s.cfg.SourceURL,
		WelcomeTitle: "Your pictures, your server.",
		WelcomeText: name + " is a small, self-hosted home for photos and short clips. " +
			"Upload, organize into albums, tag, and share by link.",
	}
}

func (s *Server) branding() models.Branding {
	if current := s.settings.Load(); current != nil {
		return current.Branding
	}
	return s.configBrandingDefaults()
}

func (s *Server) settingBrandingSources() map[string]bool {
	if current := s.settings.Load(); current != nil && current.BrandingStored != nil {
		return current.BrandingStored
	}
	return map[string]bool{}
}

// configDefaults is the policy the environment asks for, which applies to
// anything an administrator has not overridden.
func (s *Server) configDefaults() models.Settings {
	return models.Settings{
		SignupMode:            s.cfg.SignupMode,
		AllowAnonymousUploads: s.cfg.AllowAnonymousUploads,
		AnonymousTTL:          s.cfg.AnonymousTTL,
		DefaultVisibility:     s.cfg.DefaultVisibility,
		MaxTotalBytes:         s.cfg.MaxTotalBytes,
	}
}

// policy is the current instance policy.
func (s *Server) policy() models.Settings {
	if current := s.settings.Load(); current != nil {
		return current.Values
	}
	// Only reachable if the server was constructed without loading, which
	// should not happen; the configuration is the safe answer.
	return s.configDefaults()
}

// settingSources reports which settings are currently overridden.
func (s *Server) settingSources() map[string]bool {
	if current := s.settings.Load(); current != nil && current.Stored != nil {
		return current.Stored
	}
	return map[string]bool{}
}

// settingsView backs the instance settings page.
type settingsView struct {
	Overview admin.View
	Backups  autobackup.Status
	Photos   photoSearchSetting

	base
	Branding       models.Branding
	BrandingStored map[string]bool
	CustomMascot   bool
	CustomFavicon  bool
	// SignupMode is who may make an account now, and Modes the four choices
	// in the order they are offered.
	SignupMode            join.Mode
	Modes                 []join.Mode
	AllowAnonymousUploads bool
	// Retention is the window as written for a person, for example "24h" or
	// "7d0h".
	Retention string
	// MaxTotalMB is the instance-wide ceiling, in MiB, for the form. Zero means
	// unlimited.
	MaxTotalMB int64
	// Visibility is the level a new upload gets.
	Visibility models.Visibility
	// Levels is every level, in the order they are offered.
	Levels []models.Visibility
	// Profiles are the named bundles, so the three ways of running this do not
	// have to be reconstructed setting by setting.
	Profiles []instanceProfile
	// Stored marks which settings are set here rather than in the environment.
	Stored map[string]bool
	// Config values, shown so an operator can see what clearing would restore.
	ConfigSignupMode join.Mode
	ConfigAnon       bool
	ConfigRetention  string
	ConfigVisibility models.Visibility
	ConfigMaxTotalMB int64
	AnonymousPending int
	Error            string
	Notice           string
}

// instanceProfile is a named bundle of instance policy.
//
// Personal, group, and public hosts are the same program at different points
// along a few axes rather than three programs, so the profiles are a starting
// point rather than a mode. Applying one leaves the retention window alone on
// purpose: that setting reaches backwards over uploads already stored, and a
// button labeled "Public" should not quietly purge somebody's files.
type instanceProfile struct {
	Key        string
	Name       string
	Summary    string
	SignupMode join.Mode
	Anonymous  bool
	Visibility models.Visibility
}

func instanceProfiles() []instanceProfile {
	return []instanceProfile{
		{
			Key:        "personal",
			Name:       "Personal",
			Summary:    "One person. Nobody joins, not even with an invitation, nothing is shared, and uploads are yours alone.",
			SignupMode: join.ModeClosed,
			Anonymous:  false,
			Visibility: models.VisibilityPrivate,
		},
		{
			Key:        "group",
			Name:       "Group",
			Summary:    "A community. Accounts join by invitation, uploads are visible to members, and anonymous uploads are off.",
			SignupMode: join.ModeInviteOnly,
			Anonymous:  false,
			Visibility: models.VisibilityMembers,
		},
		{
			Key:        "public",
			Name:       "Public",
			Summary:    "Open to the world. Anyone may register or upload anonymously, and uploads are public.",
			SignupMode: join.ModeOpen,
			Anonymous:  true,
			Visibility: models.VisibilityPublic,
		},
	}
}

func profileFor(key string) (instanceProfile, bool) {
	for _, profile := range instanceProfiles() {
		if profile.Key == key {
			return profile, true
		}
	}
	return instanceProfile{}, false
}

// handleAdminSettings shows the instance-wide policy.
func (s *Server) handleAdminSettings(w http.ResponseWriter, r *http.Request) {
	policy := s.policy()
	notice, problem := s.flash(r)

	pending, err := s.store.CountFiles(r.Context(), fileQueryAnonymous())
	if err != nil {
		s.log.Error("admin settings: count anonymous", "error", err)
	}

	view := settingsView{
		Overview:              admin.WithSuite(admin.Runtime(s.cfg.Version, s.Backups.Status()), "IMVAULT_"),
		Backups:               s.Backups.Status(),
		Photos:                s.photoSearchSetting(r.Context()),
		Branding:              s.branding(),
		BrandingStored:        s.settingBrandingSources(),
		SignupMode:            policy.SignupMode,
		Modes:                 join.Modes(),
		AllowAnonymousUploads: policy.AllowAnonymousUploads,
		Retention:             formatRetention(policy.AnonymousTTL),
		MaxTotalMB:            policy.MaxTotalBytes >> 20,
		Visibility:            policy.DefaultVisibility,
		Levels:                models.VisibilityLevels(),
		Profiles:              instanceProfiles(),
		Stored:                s.settingSources(),
		ConfigSignupMode:      s.cfg.SignupMode,
		ConfigAnon:            s.cfg.AllowAnonymousUploads,
		ConfigRetention:       formatRetention(s.cfg.AnonymousTTL),
		ConfigVisibility:      s.cfg.DefaultVisibility,
		ConfigMaxTotalMB:      s.cfg.MaxTotalBytes >> 20,
		AnonymousPending:      pending,
		Notice:                notice,
		Error:                 problem,
	}
	if current := s.settings.Load(); current != nil {
		view.CustomMascot, view.CustomFavicon = current.CustomMascot, current.CustomFavicon
	}
	view.base = s.base(r, "Instance settings")

	s.renderPage(w, r, http.StatusOK, "admin_settings", view)
}

// handleAdminSaveSettings applies new policy.
func (s *Server) handleAdminSaveSettings(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "That form couldn't be read. Please try again.")
		return
	}

	previous := s.policy()

	maxTotal, err := parseMegabytes(r.FormValue("max_total_mb"))
	if err != nil {
		s.redirectFlash(w, r, "/admin/settings", flashError, err.Error())
		return
	}

	next := models.Settings{
		// Absent checkboxes mean off, which is what a form sends.
		AllowAnonymousUploads: r.FormValue("allow_anonymous_uploads") == "1",
		AnonymousTTL:          previous.AnonymousTTL,
		DefaultVisibility:     models.ParseVisibility(r.FormValue("default_visibility")),
		MaxTotalBytes:         maxTotal,
	}

	applied := ""
	if key := strings.TrimSpace(r.FormValue("profile")); key != "" {
		profile, ok := profileFor(key)
		if !ok {
			s.redirectFlash(w, r, "/admin/settings", flashError, "No such profile.")
			return
		}
		// A profile sets the policy axes and leaves the retention window as it
		// is, because changing that rewrites the deadline on uploads already
		// stored.
		next.SignupMode = profile.SignupMode
		next.AllowAnonymousUploads = profile.Anonymous
		next.DefaultVisibility = profile.Visibility
		next.MaxTotalBytes = previous.MaxTotalBytes
		applied = profile.Name
	} else {
		mode, err := parseSignupMode(r, previous.SignupMode)
		if err != nil {
			s.redirectFlash(w, r, "/admin/settings", flashError, err.Error())
			return
		}
		next.SignupMode = mode
		window, err := parseRetention(r.FormValue("anonymous_ttl"))
		if err != nil {
			s.redirectFlash(w, r, "/admin/settings", flashError, err.Error())
			return
		}
		next.AnonymousTTL = window
	}

	var saveErr error
	if _, hasBranding := r.Form["site_name"]; hasBranding {
		branding := models.Branding{
			ShowVersion:  r.FormValue("show_version") == "1",
			SiteName:     strings.TrimSpace(r.FormValue("site_name")),
			SourceURL:    strings.TrimSpace(r.FormValue("source_url")),
			WelcomeTitle: strings.TrimSpace(r.FormValue("welcome_title")),
			WelcomeText:  strings.TrimSpace(r.FormValue("welcome_text")),
			HouseRules:   strings.TrimSpace(r.FormValue("house_rules")),
			OwnerContact: strings.TrimSpace(r.FormValue("owner_contact")),
			Palette:      strings.TrimSpace(r.FormValue("palette")),
		}
		if err := store.ValidateBranding(branding); err != nil {
			s.redirectFlash(w, r, "/admin/settings", flashError, err.Error())
			return
		}
		saveErr = s.store.SaveSettingsWithBranding(r.Context(), next, branding)
	} else {
		saveErr = s.store.SaveSettings(r.Context(), next)
	}
	if saveErr != nil {
		s.log.Error("admin: save settings", "error", saveErr)
		s.redirectFlash(w, r, "/admin/settings", flashError, "Could not save the settings.")
		return
	}
	if err := s.reloadSettings(r.Context()); err != nil {
		s.log.Error("admin: reload settings", "error", err)
		s.redirectFlash(w, r, "/admin/settings", flashError, "The settings were saved but could not be read back.")
		return
	}

	s.log.Info("instance settings changed",
		"actor", currentUser(r.Context()).ID,
		"profile", applied,
		"signup_mode", string(next.SignupMode),
		"allow_anonymous_uploads", next.AllowAnonymousUploads,
		"anonymous_ttl", next.AnonymousTTL.String(),
		"default_visibility", string(next.DefaultVisibility),
		"max_total_bytes", next.MaxTotalBytes,
	)

	notice := "Settings saved."
	if next.AnonymousTTL != previous.AnonymousTTL {
		// Only the retention window reaches backwards: uploads already stored
		// have a deadline fixed at the moment they arrived.
		changed, err := s.store.ApplyAnonymousRetention(r.Context(), next.AnonymousTTL)
		if err != nil {
			s.log.Error("admin: apply retention", "error", err)
			s.redirectFlash(w, r, "/admin/settings", flashError,
				"The settings were saved, but existing uploads could not be updated.")
			return
		}

		s.log.Info("anonymous retention applied to existing uploads",
			"actor", currentUser(r.Context()).ID,
			"window", next.AnonymousTTL.String(),
			"files", changed)

		switch changed {
		case 0:
			notice = "Settings saved. No existing anonymous upload was affected."
		case 1:
			notice = "Settings saved. The deadline on 1 existing anonymous upload was rewritten."
		default:
			notice = fmt.Sprintf("Settings saved. The deadlines on %d existing anonymous uploads were rewritten.", changed)
		}
	}

	s.redirectFlash(w, r, "/admin/settings", flashNotice, notice)
}

// handleAdminClearSettings removes the stored overrides, so the configuration
// applies again.
func (s *Server) handleAdminClearSettings(w http.ResponseWriter, r *http.Request) {
	cleared, err := s.store.ClearSettings(r.Context())
	if err != nil {
		s.log.Error("admin: clear settings", "error", err)
		s.redirectFlash(w, r, "/admin/settings", flashError, "Could not clear the settings.")
		return
	}
	if err := s.reloadSettings(r.Context()); err != nil {
		s.log.Error("admin: reload after clear", "error", err)
		s.redirectFlash(w, r, "/admin/settings", flashError, "The settings were cleared but could not be read back.")
		return
	}

	s.log.Info("instance settings cleared", "actor", currentUser(r.Context()).ID, "keys", cleared)
	s.redirectFlash(w, r, "/admin/settings", flashNotice,
		"Cleared. The configuration file is in charge again.")
}

// parseSignupMode reads the "Who can join?" radio buttons. A form without
// them leaves the mode as it was; an unknown or repeated value is refused
// rather than read as some other mode.
func parseSignupMode(r *http.Request, current join.Mode) (join.Mode, error) {
	values, present := r.PostForm["signup_mode"]
	if !present {
		return current, nil
	}
	if len(values) != 1 {
		return "", userError("Choose who can join.")
	}
	mode, err := join.ParseMode(values[0], "")
	if err != nil {
		return "", userError("Choose who can join.")
	}
	return mode, nil
}

// maxRetentionHours is the longest window that still fits in a duration.
const maxRetentionHours = int64(math.MaxInt64 / int64(time.Hour))

// errRetentionTooLong refuses a window too long to represent.
const errRetentionTooLong = userError("The retention window is too long.")

// parseRetention reads the retention window from the form.
//
// A bare number means hours, because that is what somebody typing into a
// retention field means by "24". Anything with a unit is parsed as a duration,
// with a trailing "d" for days since Go has no day unit.
func parseRetention(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, userError("The retention window is required.")
	}

	if hours, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if hours <= 0 {
			return 0, userError("The retention window must be positive.")
		}
		if hours > maxRetentionHours {
			return 0, errRetentionTooLong
		}
		return time.Duration(hours) * time.Hour, nil
	}

	if days, err := strconv.ParseInt(strings.TrimSuffix(raw, "d"), 10, 64); err == nil &&
		strings.HasSuffix(raw, "d") {
		if days <= 0 {
			return 0, userError("The retention window must be positive.")
		}
		if days > maxRetentionHours/24 {
			return 0, errRetentionTooLong
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}

	window, err := time.ParseDuration(raw)
	if err != nil {
		return 0, userError(fmt.Sprintf("Could not read %q as a duration. Try 24, 24h, or 7d.", raw))
	}
	if window <= 0 {
		return 0, userError("The retention window must be positive.")
	}
	return window, nil
}

// parseMegabytes reads a size in MiB, where zero means no ceiling. A profile
// leaves it alone for the same reason it leaves the retention window alone:
// it is an operator's decision about this particular box, not a shape of
// instance.
func parseMegabytes(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}

	megabytes, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || megabytes < 0 || megabytes > maxAdminMegabytes {
		return 0, userError("The storage ceiling must be a whole number of MiB, or blank for no ceiling.")
	}
	return megabytes << 20, nil
}

// formatRetention renders a window the way the form accepts it back: hours
// where that is exact, so a round trip does not turn 24h into 24h0m0s.
func formatRetention(window time.Duration) string {
	if window%time.Hour == 0 {
		return strconv.FormatInt(int64(window/time.Hour), 10) + "h"
	}
	if window%time.Minute == 0 {
		return strconv.FormatInt(int64(window/time.Minute), 10) + "m"
	}
	return window.String()
}

// fileQueryAnonymous selects uploads with no owner. CountFiles ignores the
// limit, and the listing takes the default.
func fileQueryAnonymous() store.FileQuery {
	return store.FileQuery{AnonymousOnly: true}
}
