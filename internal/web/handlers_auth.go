// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"github.com/airencracken/comfylib/analytics"
	"github.com/airencracken/comfylib/join"
	"github.com/airencracken/comfylib/password"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"imvault/internal/accounts"
	"imvault/internal/ids"
	"imvault/internal/invites"
	"imvault/internal/models"
	"imvault/internal/store"
)

// handleHome is the landing page; signed-in users go straight to their gallery.
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	if currentUser(r.Context()) != nil {
		// The feed, not your own gallery: the point of signing in is to see
		// what everybody has shared, not only what you put there.
		http.Redirect(w, r, "/recent", http.StatusSeeOther)
		return
	}

	// Show off a little of what the instance holds.
	recent, err := s.store.ListFiles(r.Context(), store.FileQuery{PublicOnly: true, Limit: 12})
	if err != nil {
		s.log.Error("home: list recent", "error", err)
	}

	s.renderPage(w, r, http.StatusOK, "home", homeView{
		base: s.base(r, ""),
		Grid: s.grid(r, recent, false, false, "", "Nothing public has been shared yet."),
	})
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if currentUser(r.Context()) != nil {
		http.Redirect(w, r, "/gallery", http.StatusSeeOther)
		return
	}
	s.renderPage(w, r, http.StatusOK, "login", authView{
		base: s.base(r, "Sign in"),
		Next: safeNext(r.URL.Query().Get("next")),
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "That form couldn't be read. Please try again.")
		return
	}

	username := strings.TrimSpace(r.FormValue("username"))
	pw := r.FormValue("password")
	next := safeNext(r.FormValue("next"))

	view := authView{
		base:     s.base(r, "Sign in"),
		Next:     next,
		Username: username,
	}

	// Deliberately vague error to avoid confirming which usernames exist.
	fail := func() {
		s.recordSecurity(r.Context(), analytics.RecordFailedSignIn)
		view.Error = "Incorrect username or password."
		s.renderPage(w, r, http.StatusUnauthorized, "login", view)
	}

	user, err := s.passwordAccount(r.Context(), username, pw)
	if errors.Is(err, join.ErrPending) {
		// The password was right, but the account is a request to join that
		// nobody has answered: it gets the waiting page, never a session.
		// A request that has expired fails like a wrong password.
		if s.joinPages(r).SignedIn(w, r, user.ID) == nil {
			return
		}
		fail()
		return
	}
	if err != nil {
		fail()
		return
	}

	if user.Disabled {
		s.log.Warn("login: disabled account", "username", user.Username, "remote", r.RemoteAddr)
		view.Error = "This account has been disabled."
		s.renderPage(w, r, http.StatusForbidden, "login", view)
		return
	}

	// With a second factor on, the password is only half of it: the rest is
	// proved at /login/2fa, which the pending cookie authorizes.
	if user.TwoFactorRequired() {
		if err := s.startPendingLogin(r.Context(), w, r, user.ID); err != nil {
			s.log.Error("login: start pending login", "error", err)
			s.fail(w, r, http.StatusInternalServerError, "You couldn't be signed in. Please try again.")
			return
		}
		// Where the person was going survives the second step.
		target := "/login/2fa"
		if next != "" {
			target += "?next=" + url.QueryEscape(next)
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}

	if err := s.startLoginSession(r.Context(), w, r, user.ID); err != nil {
		s.log.Error("login: start session", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "You couldn't be signed in. Please try again.")
		return
	}

	if next != "" {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, s.connect.AfterSignIn(r, "/gallery"), http.StatusSeeOther)
}

// errBadCredentials is every failed password check: an unknown username, a
// wrong password, or one past bcrypt's limit.
var errBadCredentials = errors.New("incorrect username or password")

// passwordAccount checks a username and password. It returns the account
// and nil for a member, the account and join.ErrPending for a request to
// join whose password is right, and errBadCredentials otherwise. Whether an
// account is pending is only revealed to somebody who knows its password.
func (s *Server) passwordAccount(ctx context.Context, username, pw string) (*models.User, error) {
	// A password past bcrypt's limit can never match; refuse it before
	// hashing, the same way as a wrong one.
	if !password.Fits(pw) {
		return nil, errBadCredentials
	}
	user, err := s.store.UserByUsername(ctx, username)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.log.Error("login: lookup user", "error", err)
		}
		return nil, errBadCredentials
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(pw)); err != nil {
		return nil, errBadCredentials
	}
	if user.Pending {
		return user, join.ErrPending
	}
	return user, nil
}

// admission is the outcome of checking whether a registration may proceed.
type admission struct {
	// Invite is the row to consume, or nil when none is needed.
	Invite *models.Invite
	// Refusal explains why the attempt may not proceed. Empty means it may.
	Refusal string
}

// Refusals a registration can meet before any invitation is looked at.
const (
	refusalInviteOnly = "This instance is by invitation. Enter the code you were given."
	refusalAskToJoin  = "This instance takes requests to join. Ask to join, or enter the invitation you were given."
	refusalClosed     = "This instance is not taking new accounts, not even with an invitation."
)

// admit decides whether a registration may go ahead, and against which
// invitation.
//
// A valid invitation admits in every sign-up mode but closed, and skips
// approval in requests mode: it is a deliberate grant by an administrator or
// a member they trusted with invitations. Closed means closed: nobody makes
// an account on the web, and the code is not even looked up.
func (s *Server) admit(ctx context.Context, code string) admission {
	mode := s.signupMode()
	code = strings.TrimSpace(code)

	if !mode.AdmitsInvitations() {
		return admission{Refusal: refusalClosed}
	}
	if code == "" {
		switch mode {
		case join.ModeOpen:
			return admission{}
		case join.ModeRequests:
			return admission{Refusal: refusalAskToJoin}
		default:
			return admission{Refusal: refusalInviteOnly}
		}
	}

	// Every refusal reads the same. Telling a stranger whether a code is
	// unknown, wrong, or spent would confirm which codes exist.
	const unusable = "That invitation is not valid, or has already been used."
	rejected := func() admission {
		s.recordSecurity(ctx, analytics.RecordRejectedToken)
		return admission{Refusal: unusable}
	}

	if found := s.linkInvite(ctx, code); found != nil {
		if !found.Usable(time.Now()) {
			return rejected()
		}
		return admission{Invite: found}
	}
	prefix, ok := invites.Split(code)
	if !ok {
		return rejected()
	}
	found, hash, err := s.store.InviteForRedemption(ctx, prefix)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.log.Error("admit: look up invitation", "error", err)
		}
		return rejected()
	}
	// Looking the row up by prefix narrows the search; it does not
	// authenticate anything. Only a digest match does.
	if !invites.Verify(code, hash) {
		return rejected()
	}
	// A revoked, expired, or used-up code is refused here for a clear message;
	// the redemption enforces the same conditions atomically, which is what
	// stops two people consuming the last use at once.
	if !found.Usable(time.Now()) {
		return rejected()
	}

	return admission{Invite: found}
}

func (s *Server) handleRegisterPage(w http.ResponseWriter, r *http.Request) {
	if currentUser(r.Context()) != nil {
		http.Redirect(w, r, "/gallery", http.StatusSeeOther)
		return
	}

	invite := strings.TrimSpace(r.URL.Query().Get("invite"))
	mode := s.signupMode()
	// Somebody without an invitation asks to join instead. "Have an
	// invitation?" links here with an empty invite parameter, which shows
	// the form to type one into.
	if mode == join.ModeRequests && !r.URL.Query().Has("invite") {
		http.Redirect(w, r, joinPrefix, http.StatusSeeOther)
		return
	}

	// The page is shown in invite-only mode because that is where an
	// invitation is entered, and in closed mode to say so.
	status := http.StatusOK
	if mode == join.ModeClosed {
		status = http.StatusForbidden
	}
	view := authView{
		base:   s.base(r, "Create account"),
		Invite: invite,
	}
	view.setMode(mode)
	s.renderPage(w, r, status, "register", view)
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "That form couldn't be read. Please try again.")
		return
	}

	username := strings.TrimSpace(r.FormValue("username"))
	email := strings.TrimSpace(r.FormValue("email"))
	password := r.FormValue("password")

	invite := strings.TrimSpace(r.FormValue("invite"))
	mode := s.signupMode()
	if mode == join.ModeRequests && !r.PostForm.Has("invite") {
		http.Redirect(w, r, joinPrefix, http.StatusSeeOther)
		return
	}
	view := authView{
		base:     s.base(r, "Create account"),
		Username: username,
		Email:    email,
		Invite:   invite,
	}
	view.setMode(mode)
	renderErr := func(status int, message string) {
		view.Error = message
		s.renderPage(w, r, status, "register", view)
	}

	// Whether this attempt may proceed at all, and against which invitation.
	decision := s.admit(r.Context(), invite)
	if decision.Refusal != "" {
		renderErr(http.StatusForbidden, decision.Refusal)
		return
	}
	if err := accounts.ValidateRegistration(username, email, password); err != nil {
		renderErr(http.StatusBadRequest, err.Error())
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		s.log.Error("register: hash password", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Your account couldn't be created. Please try again.")
		return
	}

	newcomer := store.NewUser{
		Username:     username,
		Email:        email,
		PasswordHash: string(hash),
		Role:         models.RoleMember,
		QuotaBytes:   s.cfg.DefaultQuotaBytes,
	}

	// With an invitation, the account and the consumed use are one transaction,
	// so registering a taken username does not burn the code and a use cannot
	// disappear without an account to show for it.
	var user *models.User
	if decision.Invite != nil {
		user, err = s.store.RegisterWithInvite(r.Context(), newcomer, decision.Invite.ID)
	} else {
		user, err = s.store.CreateUser(r.Context(), newcomer)
	}
	if err != nil {
		switch {
		case errors.Is(err, store.ErrConflict):
			renderErr(http.StatusConflict, "That username is already taken.")
		case errors.Is(err, store.ErrInviteUnusable):
			s.recordSecurity(r.Context(), analytics.RecordRejectedToken)
			renderErr(http.StatusForbidden,
				"That invitation is not valid, or has already been used.")
		default:
			s.log.Error("register: create user", "error", err)
			s.fail(w, r, http.StatusInternalServerError, "Your account couldn't be created. Please try again.")
		}
		return
	}

	if decision.Invite != nil {
		s.log.Info("account registered with an invitation",
			"user", user.ID, "invite", decision.Invite.ID, "prefix", decision.Invite.Prefix)
	}
	s.finishRegistration(w, r, user)
}

func (s *Server) finishRegistration(w http.ResponseWriter, r *http.Request, user *models.User) {
	if err := s.startLoginSession(r.Context(), w, r, user.ID); err != nil {
		s.log.Error("register: start session", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Your account was created, but signing in failed. Please sign in.")
		return
	}

	// Confirming the address is optional and never gates anything, so a failure
	// here must not fail the registration.
	if user.Email != "" {
		if err := s.sendVerificationEmail(r.Context(), r, user); err != nil {
			s.log.Error("register: send verification", "user", user.ID, "error", err)
		}
	}

	s.redirectFlash(w, r, s.connect.AfterSignIn(r, "/gallery"), flashNotice, "Welcome to "+s.branding().SiteName+".")
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(s.cookieName(r, sessionCookie)); err == nil && c.Value != "" {
		if err := s.store.DeleteSession(r.Context(), hashToken(c.Value)); err != nil {
			s.log.Error("logout: delete session", "error", err)
		}
	}
	s.clearSessionCookie(w, r)

	if isHTMX(r) {
		hxRedirect(w, "/")
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// startSession creates a session row and sets the cookie.
func (s *Server) startSession(ctx context.Context, w http.ResponseWriter, r *http.Request, userID int64) error {
	_, err := s.newSession(ctx, w, r, userID)
	return err
}

func (s *Server) startLoginSession(ctx context.Context, w http.ResponseWriter, r *http.Request, userID int64) error {
	_, err := s.newSession(ctx, w, r, userID)
	return err
}

// newSession creates a session row, sets its cookie and the CSRF token bound
// to it, and returns the session token.
func (s *Server) newSession(ctx context.Context, w http.ResponseWriter, r *http.Request, userID int64) (string, error) {
	token := ids.Token(32)
	expires := time.Now().Add(s.cfg.SessionTTL)

	if err := s.store.CreateSession(ctx, hashToken(token), userID, expires); err != nil {
		return "", err
	}
	s.setCSRFCookie(w, r, sessionCSRFToken(token))

	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName(r, sessionCookie),
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.secureCookies(r),
		Expires:  expires,
		MaxAge:   int(s.cfg.SessionTTL.Seconds()),
	})
	return token, nil
}

// maxNextLength bounds a redirect target carried through a form.
const maxNextLength = 2048

// safeNext only allows same-site relative redirect targets.
//
// A prefix check is not enough on its own. Browsers read a backslash as a
// slash and drop tabs and newlines from URLs, so "/\evil.example" and
// "/<TAB>/evil.example" both arrive at another site. So the target has to be
// plain printable ASCII with no backslash, and has to parse as a path with no
// scheme and no host.
func safeNext(next string) string {
	if next == "" || len(next) > maxNextLength {
		return ""
	}
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		return ""
	}
	for i := 0; i < len(next); i++ {
		if c := next[i]; c <= ' ' || c >= 0x7f || c == '\\' {
			return ""
		}
	}
	parsed, err := url.Parse(next)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil ||
		parsed.Opaque != "" || !strings.HasPrefix(parsed.Path, "/") {
		return ""
	}
	return next
}

// canViewVisibility reports whether a viewer may see content at a given level,
// ignoring ownership. Ownership is checked separately, because the owner can
// always see their own.
func canViewVisibility(user *models.User, visibility models.Visibility) bool {
	switch visibility {
	case models.VisibilityPublic:
		return true
	case models.VisibilityMembers:
		return user != nil
	default:
		return false
	}
}

// ownsFile reports whether the account uploaded the file.
//
// It takes no administrative bypass, on purpose. An album may widen *who* can
// add, but nobody puts somebody else's upload into an album, administrator
// included: the contributor and the uploader are the same person, and that is
// what keeps sharing from becoming a way to shuffle files around.
func ownsFile(user *models.User, f *models.File) bool {
	return user != nil && f.UserID != nil && *f.UserID == user.ID
}

// ownsAlbum reports whether the account created the album.
func ownsAlbum(user *models.User, a *models.Album) bool {
	return user != nil && a.UserID == user.ID
}

// canModerateContent reports whether the account may act on other people's
// content: look at it, and remove it.
func canModerateContent(user *models.User) bool {
	return user != nil && user.CanModerate()
}

// canChangeFile reports whether the account may change what a file *is*: its
// visibility and its tags. The owner and administrators may; a moderator may
// not, and that line matters.
//
// Publishing somebody's private upload is not a moderation action, and a
// moderator who could republish content would be an escalation rather than a
// safeguard. Removing a bad file is the moderation action, and that is
// canDeleteFile.
func canChangeFile(user *models.User, f *models.File) bool {
	return ownsFile(user, f) || (user != nil && user.IsAdmin())
}

// canDeleteFile reports whether the account may remove a file: the owner, a
// moderator, or an administrator.
func canDeleteFile(user *models.User, f *models.File) bool {
	return ownsFile(user, f) || canModerateContent(user)
}

// canViewFile reports whether the account may see the file's content.
//
// A moderator can see anything, because judging content you are not allowed to
// look at is not possible. That is a real consequence of the role, which is why
// the interface says so before granting it.
func canViewFile(user *models.User, f *models.File) bool {
	return canViewVisibility(user, f.Visibility) || canDeleteFile(user, f)
}

// canAdministerAlbum reports whether the account may change what an album is:
// its title, its description, its visibility, and who may contribute. The owner
// and administrators may; a moderator may not, for the same reason it may not
// republish a file.
func canAdministerAlbum(user *models.User, a *models.Album) bool {
	return ownsAlbum(user, a) || (user != nil && user.IsAdmin())
}

// canDeleteAlbum reports whether the account may remove an album. A moderator
// may, because an album is content; changing one is not.
func canDeleteAlbum(user *models.User, a *models.Album) bool {
	return ownsAlbum(user, a) || canModerateContent(user)
}

// canViewAlbum reports whether the account may see the album's page.
func canViewAlbum(user *models.User, a *models.Album) bool {
	return canViewVisibility(user, a.Visibility) ||
		canAdministerAlbum(user, a) || canModerateContent(user)
}

// canContributeToAlbum reports whether user may add their own files to album.
//
// The owner and administrators always can. On a shared album, any account that
// can see the album can as well. Either way only the contributor's *own* files
// may be added, which is what keeps sharing from becoming a way to shuffle
// somebody else's uploads around.
func canContributeToAlbum(user *models.User, a *models.Album) bool {
	if canAdministerAlbum(user, a) {
		return true
	}
	return user != nil && a.Access.Shared() && canViewAlbum(user, a)
}
