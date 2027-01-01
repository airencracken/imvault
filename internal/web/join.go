// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/airencracken/comfylib/clientip"
	"github.com/airencracken/comfylib/displaytime"
	"github.com/airencracken/comfylib/join"
	"golang.org/x/crypto/bcrypt"

	"imvault/internal/accounts"
	"imvault/internal/models"
)

// joinPrefix is where the request form and the waiting page live.
const joinPrefix = "/join"

// joinTicketPurpose labels the key that signs waiting tickets.
const joinTicketPurpose = "join-waiting-ticket"

// setupJoin wires comfylib join to the users table, the instance's sign-up
// mode and the administrators' limits.
func (s *Server) setupJoin() error {
	requests, err := join.New(join.Config{
		Store:    s.store.JoinRequests(s.cfg.DefaultQuotaBytes),
		Mode:     func(context.Context) (join.Mode, error) { return s.policy().SignupMode, nil },
		Hash:     hashPassword,
		Username: joinUsername,
		Secret:   s.secrets.Derive(joinTicketPurpose),
		Limits:   s.store.JoinLimits,
		// Blank keeps join's own "That username is already taken.", which is
		// exactly what registration says.
		Notify: s.notifyJoinRequest,
		Log:    s.log,
		Now:    s.joinNow,
	})
	if err != nil {
		return fmt.Errorf("web: requests to join: %w", err)
	}
	// Cookies follow the request, as the session's do: a request over HTTPS
	// gets Secure, __Host- cookies, and plain HTTP the bare ones. Each set
	// of pages reads only its own cookies.
	pages := [2]*join.Pages{}
	for i, secure := range []bool{false, true} {
		pages[i], err = requests.Pages(join.PagesConfig{
			Prefix:       joinPrefix,
			SignIn:       "/login",
			Cookie:       "imvault",
			Secure:       secure,
			RateKey:      func(r *http.Request) string { return clientip.NetworkKey(s.clientIP(r)) },
			Site:         s.cfg.Name,
			UsernameHint: "3 to 32 letters, digits, dots, dashes or underscores.",
			Layout:       s.joinLayout,
			From:         s.shareLinkSource,
		})
		if err != nil {
			return fmt.Errorf("web: requests to join: %w", err)
		}
	}
	s.joinRequests, s.joinPagesPlain, s.joinPagesSecure = requests, pages[0], pages[1]
	return nil
}

// joinPages returns the pages whose cookies suit the request.
func (s *Server) joinPages(r *http.Request) *join.Pages {
	if s.secureCookies(r) {
		return s.joinPagesSecure
	}
	return s.joinPagesPlain
}

// joinNow is the clock requests to join run on: the real one, moved by
// joinOffset, which only tests change.
func (s *Server) joinNow() time.Time {
	return time.Now().Add(time.Duration(s.joinOffset.Load()))
}

// hashPassword is the hash every password account here uses.
func hashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// displayTimes formats dates in the viewer's timezone.
func displayTimes(r *http.Request) displaytime.Formatter {
	return displaytime.New(preferredTimezone(r))
}

// joinUsername applies the username rule registration applies.
func joinUsername(username string) error {
	if !accounts.ValidUsername(username) {
		return userError("Username must be 3-32 characters, using letters, digits, dot, dash or underscore.")
	}
	return nil
}

// joinView frames join's pages in the site's own layout.
type joinView struct {
	base
	Content template.HTML
}

// joinLayout renders a join page inside the site's layout, under its usual
// headers. A browser on these pages is never signed in as a member.
func (s *Server) joinLayout(w http.ResponseWriter, r *http.Request, status int, title string, content template.HTML) {
	s.renderPage(w, r, status, "join", joinView{base: s.base(r, title), Content: content})
}

// joinHandler serves the pages under joinPrefix. Sending a request makes an
// account, so posts share the sign-in budget as registration does, on top of
// join's own hourly limit per visitor.
func (s *Server) joinHandler() http.Handler {
	serve := func(w http.ResponseWriter, r *http.Request) { s.joinPages(r).ServeHTTP(w, r) }
	limited := s.rateLimitLogins(serve)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if currentUser(r.Context()) != nil {
			// A member has nothing to ask for.
			http.Redirect(w, r, "/recent", http.StatusSeeOther)
			return
		}
		if r.Method == http.MethodPost {
			limited(w, r)
			return
		}
		serve(w, r)
	})
}

// isJoinPath reports whether the request is for join's own pages, whose forms
// carry join's CSRF tokens rather than the session's.
func isJoinPath(r *http.Request) bool {
	return r.URL.Path == joinPrefix || strings.HasPrefix(r.URL.Path, joinPrefix+"/")
}

// redirectPending sends a browser holding a live waiting ticket to the waiting
// page, and reports whether it did. Member routes call it where they find
// nobody signed in.
func (s *Server) redirectPending(w http.ResponseWriter, r *http.Request) bool {
	if s.joinRequests == nil {
		return false
	}
	pages := s.joinPages(r)
	if isHTMX(r) {
		if _, ok := pages.Pending(r); ok {
			hxRedirect(w, pages.WaitingPath())
			return true
		}
		return false
	}
	return pages.RedirectPending(w, r)
}

// joinRequestCount is the badge count for administrators, or zero for
// anybody else and on any error.
func (s *Server) joinRequestCount(ctx context.Context, user *models.User) int {
	if !user.IsAdmin() || s.joinRequests == nil {
		return 0
	}
	n, err := s.joinRequests.Count(ctx)
	if err != nil {
		s.log.Warn("count requests to join", "error", err)
		return 0
	}
	return n
}

// notifyJoinRequest emails every administrator with a confirmed address
// about a new request, through the outbound mail queue. The email names the
// request and links to the queue; nothing in it approves anybody.
func (s *Server) notifyJoinRequest(ctx context.Context, request join.Request) error {
	if !s.mail.Enabled() {
		return nil
	}
	queue, err := s.emailLink("/admin/requests")
	if err != nil {
		return err
	}
	recipients, err := s.store.JoinOwnerAddresses(ctx)
	if err != nil {
		return err
	}
	waiting, err := s.joinRequests.Count(ctx)
	if err != nil {
		return err
	}
	from, err := s.linkFrom(ctx, request.Via)
	if err != nil {
		return err
	}
	var messages []join.Mail
	for _, to := range recipients {
		messages = append(messages, join.Mail{To: to, Site: s.branding().SiteName, Queue: queue, Request: request, From: from, Waiting: waiting})
	}
	// The requester is not kept waiting for the relay.
	s.inBackground(func(ctx context.Context) {
		for _, m := range messages {
			msg, err := join.OwnerMail(m)
			if err == nil {
				err = s.mail.Send(ctx, msg)
			}
			if err != nil {
				s.log.Error("email administrators about a request to join", "request", request.ID, "error", err)
			}
		}
	})
	return nil
}

// expireJoinRequests deletes requests nobody answered in time. It runs with
// the rest of the periodic cleanup.
func (s *Server) expireJoinRequests(ctx context.Context) {
	if s.joinRequests == nil {
		return
	}
	n, err := s.joinRequests.Expire(ctx)
	if err != nil {
		s.log.Error("cleanup: expire requests to join", "error", err)
		return
	}
	if n > 0 {
		s.log.Info("cleanup: expired requests to join", "requests", n)
	}
}

// joinRequestsView backs the administrators' queue.
type joinRequestsView struct {
	base
	Queue  template.HTML
	Limits template.HTML
}

// handleJoinRequests shows the waiting requests and the two limits.
func (s *Server) handleJoinRequests(w http.ResponseWriter, r *http.Request) {
	s.renderJoinRequests(w, r, http.StatusOK, "", "")
}

func (s *Server) renderJoinRequests(w http.ResponseWriter, r *http.Request, status int, problem, limitsProblem string) {
	ctx := r.Context()
	// The page is a good moment to drop what has expired, as well as the
	// periodic cleanup.
	s.expireJoinRequests(ctx)
	list, err := s.joinRequests.List(ctx)
	if err != nil {
		s.log.Error("admin: list requests to join", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	paused, err := s.joinRequests.Paused(ctx)
	if err != nil {
		s.log.Error("admin: requests paused", "error", err)
	}
	limits, err := s.joinRequests.Limits(ctx)
	if err != nil {
		s.log.Error("admin: read join limits", "error", err)
		limits = join.DefaultLimits()
	}
	view := joinRequestsView{base: s.base(r, "Requests to join")}
	if problem != "" {
		view.Error = problem
	}
	notice := view.Notice
	view.Notice = ""
	view.Queue = join.Queue{Requests: list, Labels: s.requestLabels(ctx, list), Action: "/admin/requests", CSRFField: csrfField, CSRF: csrfToken(ctx),
		Now: s.joinNow(), Times: displayTimes(r), Notice: notice, Paused: paused}.HTML()
	view.Limits = join.LimitsForm{Action: "/admin/requests/limits", Limits: limits, CSRFField: csrfField, CSRF: csrfToken(ctx),
		Error: limitsProblem}.HTML()
	s.renderPage(w, r, status, "admin_requests", view)
}

// handleJoinDecision approves or declines one request.
func (s *Server) handleJoinDecision(w http.ResponseWriter, r *http.Request) {
	admin := currentUser(r.Context())
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "That form couldn't be read. Please try again.")
		return
	}
	decision, err := join.ParseDecision(r.PostForm)
	if err != nil {
		s.renderJoinRequests(w, r, http.StatusBadRequest, "That decision could not be read. Nothing was changed.", "")
		return
	}
	request, lookupErr := s.joinRequests.Lookup(r.Context(), decision.Key.ID)
	err = s.joinRequests.Decide(r.Context(), decision, admin.ID)
	switch {
	case errors.Is(err, join.ErrNotFound):
		s.renderJoinRequests(w, r, http.StatusConflict, "That request is no longer waiting.", "")
		return
	case err != nil:
		s.log.Error("admin: decide a request to join", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	name := "the account"
	if lookupErr == nil {
		name = request.Username
	}
	notice := "Approved " + name + ". They can sign in now."
	if decision.Action == join.Decline {
		notice = "Declined " + name + ". The request was deleted."
	}
	s.log.Info("request to join decided", "actor", admin.ID, "account", decision.Key.ID, "decision", string(decision.Action))
	s.redirectFlash(w, r, "/admin/requests", flashNotice, notice)
}

// handleJoinLimits saves the two limits.
func (s *Server) handleJoinLimits(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "That form couldn't be read. Please try again.")
		return
	}
	limits, err := join.ParseLimitsForm(r.PostForm)
	if err != nil {
		s.renderJoinRequests(w, r, http.StatusBadRequest, "", join.ErrLimits.Error())
		return
	}
	if err := s.store.SetJoinLimits(r.Context(), limits); err != nil {
		s.log.Error("admin: save join limits", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong on our side. Please try again.")
		return
	}
	s.log.Info("join limits changed", "actor", currentUser(r.Context()).ID, "waiting", limits.Waiting, "per_hour", limits.PerHour)
	s.redirectFlash(w, r, "/admin/requests", flashNotice, "Limits saved.")
}

// joinRecord is the line on a member's admin entry saying the account joined
// by request, or nothing for one that did not.
func (s *Server) joinRecord(r *http.Request, user *models.User) template.HTML {
	if user == nil || !user.JoinedByRequest || s.joinRequests == nil {
		return ""
	}
	request, err := s.joinRequests.Lookup(r.Context(), user.ID)
	if err != nil {
		s.log.Warn("admin: look up join record", "user", user.ID, "error", err)
		return ""
	}
	approver := ""
	if request.Approver > 0 {
		if who, err := s.store.UserByID(r.Context(), request.Approver); err == nil {
			approver = who.Username
		}
	}
	return join.Record{Request: request, Approver: approver, Times: displayTimes(r)}.HTML()
}

// signupMode is the instance's current sign-up mode.
func (s *Server) signupMode() join.Mode { return s.policy().SignupMode }
