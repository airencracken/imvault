// SPDX-License-Identifier: AGPL-3.0-or-later

// Package web implements the HTTP surface: pages, HTMX fragments and the
// binary image endpoints.
package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"github.com/airencracken/comfylib/analytics"
	"github.com/airencracken/comfylib/apiscope"
	"github.com/airencracken/comfylib/autobackup"
	"github.com/airencracken/comfylib/connect"
	"github.com/airencracken/comfylib/join"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/airencracken/comfylib/reference"
	"github.com/airencracken/comfylib/sharelink"
	"github.com/airencracken/comfylib/smtp"
	"github.com/airencracken/comfylib/ui"

	"github.com/airencracken/comfylib/ratelimit"
	"imvault/internal/apikeys"
	"imvault/internal/config"
	"imvault/internal/media"
	"imvault/internal/oidc"
	"imvault/internal/secrets"
	"imvault/internal/storage"
	"imvault/internal/store"
)

//go:embed templates
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

// Server holds the application dependencies and the routing table.
type Server struct {
	Backups *autobackup.Runner
	// Pictures looks at photos for search. It is set before the workers start,
	// or left empty for a server without photo search.
	Pictures PictureReader
	// look wakes the background pass that uses it.
	look chan struct{}
	// api is the scoped router every /api/v1/ route is registered on.
	api *apiscope.Router
	// monitor counts requests per route for the site health dashboard.
	monitor *analytics.Monitor

	cfg     *config.Config
	store   *store.Store
	objects storage.Backend
	media   *media.Processor
	mail    smtp.Sender
	secrets *secrets.Cipher
	log     *slog.Logger
	render  *renderer
	// shareLinks makes, resolves and revokes album share links.
	shareLinks *sharelink.Links
	// oidc is the optional identity provider. It resolves on first use, so an
	// issuer that is briefly unreachable does not need a restart.
	oidc    *oidc.Lazy
	uploads *ratelimit.Limiter
	logins  *ratelimit.Limiter
	// settings holds the instance policy, cached because it is read on nearly
	// every request and only ever written by the admin page.
	settings atomic.Pointer[settingSource]
	handler  http.Handler
	// mailRetryInterval is how often the outbound queue is swept.
	mailRetryInterval time.Duration
	// processing bounds how many uploads are worked on at once, across
	// everybody. Rate limiting is per identity and does not bound the total.
	processing   *gate
	exports      *gate
	photoReviews *gate
	// albumZips bounds how many album downloads stream at once, since each
	// one holds a connection and reads every file in the album.
	albumZips *gate
	// folkweaveURL is Folkweave's address from the Apps setting, or empty
	// when the suite has no Folkweave to share to.
	folkweaveURL string
	// formReadTimeout and uploadReadTimeout bound how long a request body may
	// take to arrive. They are fields so a test can shorten them.
	formReadTimeout   time.Duration
	uploadReadTimeout time.Duration
	content           contentLocks
	resends           savedUploads
	// flashKey signs the messages carried across redirects.
	flashKey []byte
	// background tracks work a request started and did not wait for.
	background sync.WaitGroup
	// joinRequests and joinPages are comfylib join: requests to join, the
	// form, the waiting page and the waiting ticket.
	joinRequests    *join.Requests
	joinPagesPlain  *join.Pages
	joinPagesSecure *join.Pages
	// connect serves Overlook's one-approval connections.
	connect *connect.Provider
	// disables counts, by member ID, how often each account was disabled since
	// this server started, as an *atomic.Int64. See connectStamp.
	disables sync.Map
	// joinOffset moves the clock requests to join run on. Only tests set it.
	joinOffset atomic.Int64
	// mapCache holds fetched static maps so repeated views do not spend a
	// provider's quota. The key is the fully substituted provider URL.
	mapMu    sync.Mutex
	mapCache map[string]mapImage
}

// New constructs a Server and installs the middleware chain.
func New(cfg *config.Config, st *store.Store, objects storage.Backend, proc *media.Processor, sender smtp.Sender, cipher *secrets.Cipher, log *slog.Logger) (*Server, error) {
	if cfg.WitmootURL != "" {
		if _, err := reference.Handoff(cfg.WitmootURL, reference.Draft{Source: "https://source.invalid"}); err != nil {
			return nil, err
		}
	}
	if cfg.Version == "" {
		cfg.Version = "devel"
	}
	r, err := newRenderer()
	if err != nil {
		return nil, err
	}

	shareLinks, err := newShareLinks(st)
	if err != nil {
		return nil, err
	}

	s := &Server{
		look:              make(chan struct{}, 1),
		shareLinks:        shareLinks,
		cfg:               cfg,
		store:             st,
		monitor:           analytics.NewMonitor(st.AnalyticsDB()),
		objects:           objects,
		media:             proc,
		mail:              sender,
		secrets:           cipher,
		log:               log,
		render:            r,
		uploads:           ratelimit.New(cfg.UploadRatePerHour, cfg.UploadBurst),
		logins:            ratelimit.New(cfg.LoginRatePerHour, cfg.LoginBurst),
		mailRetryInterval: cfg.MailRetryInterval,
		processing:        newGate(cfg.MaxConcurrentUploads),
		exports:           newGate(1),
		photoReviews:      newGate(2),
		albumZips:         newGate(maxConcurrentAlbumZips),
		folkweaveURL:      folkweaveAddress(os.Getenv("IMVAULT_APPS")),
		flashKey:          newFlashKey(),
		formReadTimeout:   formReadTimeout,
		uploadReadTimeout: uploadReadTimeout,
		// The provider is not contacted here: discovery happens on first use,
		// so an issuer that is briefly unreachable does not stop the instance
		// from serving, and does not need a restart once it is back.
		oidc: oidc.NewLazy(oidc.Config{
			Issuer:         cfg.OIDCIssuer,
			ClientID:       cfg.OIDCClientID,
			ClientSecret:   cfg.OIDCClientSecret,
			Name:           cfg.OIDCName,
			Scopes:         cfg.OIDCScopes,
			AllowedDomains: cfg.OIDCAllowedDomains,
		}),
	}

	// Two-factor authentication cannot work without a key, so a wiring mistake
	// should stop the process rather than surface as a 500 the first time
	// somebody tries to enroll.
	if s.secrets == nil {
		return nil, errors.New("web: a secret key is required")
	}

	if err := s.installSettings(context.Background()); err != nil {
		return nil, err
	}
	if err := s.setupJoin(); err != nil {
		return nil, err
	}

	if err := s.setupConnect(); err != nil {
		return nil, err
	}

	s.api = s.apiRoutes()
	mux := s.routes()

	// Order matters: session and API-key authentication run before the CSRF
	// check, because a request authenticated by a bearer token is not
	// vulnerable to CSRF and must be exempt.
	// The semicolon rewrite runs before the CSRF middleware, which parses the
	// form to find its token, and therefore before anything else can read a
	// field and find it missing.
	if err = s.registerSharedSignIn(mux); err != nil {
		return nil, err
	}
	s.handler = s.recoverMW(securityHeadersMW(s.logMW(s.connectMW(s.sessionMW(s.apiAuthMW(s.requestLimitsMW(s.semicolonMW(s.csrfMW(analytics.Maintenance(s.store.AnalyticsDB(), s.monitor.Middleware(mux)))))))))))
	return s, nil
}

// Handler returns the fully wrapped HTTP handler.
func (s *Server) Handler() http.Handler { return s.handler }

// StartCleanup runs the retention reaper until ctx is canceled. It is safe to
// call in a goroutine.
func (s *Server) StartCleanup(ctx context.Context) {
	s.cleanupLoop(ctx)
}

// StartWorkers runs every background loop until ctx is canceled.
func (s *Server) StartWorkers(ctx context.Context) {
	go s.StartCleanup(ctx)
	go s.StartMailRetry(ctx)
	go s.measureLoop(ctx)
	go s.lookLoop(ctx)
}

// routes builds the ServeMux. Patterns use Go 1.22 method-and-wildcard syntax.
func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()

	staticSub, err := fsSub(staticFS, "static")
	if err != nil {
		panic(fmt.Sprintf("web: static assets: %v", err))
	}
	mux.Handle("GET /static/", http.StripPrefix("/static/", ui.Static(staticSub)))
	mux.Handle("GET /static/comfyware/", http.StripPrefix("/static/comfyware/", ui.Static(ui.Assets())))
	mux.HandleFunc("GET /branding/{name}", s.handleBrandingAsset)

	mux.HandleFunc("GET /healthz", s.handleHealth)

	// Authentication. Everything that checks a credential, mints an account,
	// or sends mail on an anonymous request shares the sign-in budget, so none
	// of them is a way around it.
	mux.HandleFunc("GET /{$}", s.handleHome)
	mux.HandleFunc("GET /about", s.handleAbout)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.rateLimitLogins(s.handleLogin))
	mux.HandleFunc("GET /login/2fa", s.handleLoginTwoFactorPage)
	mux.HandleFunc("POST /login/2fa", s.rateLimitLogins(s.handleLoginTwoFactor))
	mux.HandleFunc("GET /register", s.handleRegisterPage)
	mux.HandleFunc("GET /auth/oidc/start", s.handleOIDCStart)
	mux.HandleFunc("GET /auth/oidc/callback", s.handleOIDCCallback)
	mux.HandleFunc("GET /auth/oidc/complete", s.handleOIDCComplete)
	mux.HandleFunc("POST /auth/oidc/complete", s.rateLimitLogins(s.handleOIDCCompleteSubmit))
	mux.HandleFunc("POST /register", s.rateLimitLogins(s.handleRegister))
	// Requests to join: the form, the waiting page and its two buttons.
	mux.Handle(joinPrefix, s.joinHandler())
	mux.Handle(joinPrefix+"/", s.joinHandler())
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.HandleFunc("GET /forgot", s.handleForgotPage)
	mux.HandleFunc("POST /forgot", s.rateLimitLogins(s.handleForgot))
	mux.HandleFunc("GET /reset/{token}", s.handleResetPage)
	mux.HandleFunc("POST /reset/{token}", s.rateLimitLogins(s.handleReset))
	mux.HandleFunc("GET /verify/{token}", s.handleVerifyEmail)

	// Library
	mux.HandleFunc("GET /moments", s.requireUser(s.showMoments))
	mux.HandleFunc("POST /moments", s.requireUser(s.keepMoment))
	mux.HandleFunc("GET /f/{id}/similar", s.requireUser(s.handleSimilar))
	mux.HandleFunc("GET /gallery", s.requireUser(s.handleGallery))
	mux.HandleFunc("POST /gallery/tags", s.requireUser(s.handleBulkTags))
	mux.HandleFunc("POST /gallery/{action}", s.requireUser(s.handleBulkLibrary))
	mux.HandleFunc("GET /trash", s.requireUser(s.handleTrash))
	mux.HandleFunc("GET /duplicates", s.requireUser(s.handleDuplicateReview))
	mux.HandleFunc("GET /photo-stacks", s.requireUser(s.showPhotoStacks))
	mux.HandleFunc("GET /photo-stacks/{stack}", s.requireUser(s.showPhotoStacks))
	mux.HandleFunc("POST /photo-stacks", s.requireUser(s.changePhotoStack))
	mux.HandleFunc("POST /photo-stacks/{stack}", s.requireUser(s.changePhotoStack))
	mux.HandleFunc("GET /duplicates/{id}", s.requireUser(s.handleDuplicateReview))
	mux.HandleFunc("GET /duplicates/lookalikes", s.requireUser(s.showLookalikes))
	mux.HandleFunc("GET /duplicates/blurry", s.requireUser(s.showBlurry))
	mux.HandleFunc("POST /duplicates/{answer}", s.requireUser(s.answerPhotoLooks))
	mux.HandleFunc("GET /trash/{id}/thumb", s.requireUser(s.handleTrashThumb))
	mux.HandleFunc("POST /trash/{id}/restore", s.requireUser(s.handleTrashRestore))
	mux.HandleFunc("POST /trash/{id}/purge", s.requireUser(s.handleTrashPurge))
	mux.HandleFunc("GET /favorites", s.requireUser(s.handleFavorites))
	mux.HandleFunc("GET /recent", s.requireUser(s.handleRecent))
	mux.HandleFunc("GET /upload", s.handleUploadPage)
	mux.HandleFunc("POST /upload", s.rateLimitUploads(s.handleUpload))
	mux.HandleFunc("POST /upload/review", s.requireUser(s.handleUploadReview))

	// Individual files
	mux.HandleFunc("GET /f/{id}", s.handleFilePage)
	mux.HandleFunc("GET /f/{id}/raw", s.handleFileRaw)
	mux.HandleFunc("GET /f/{id}/thumb", s.handleFileThumb)
	mux.HandleFunc("GET /f/{id}/preview", s.handleFilePreview)
	mux.HandleFunc("GET /f/{id}/rotated", s.handleRotatedDownload)
	mux.HandleFunc("GET /f/{id}/map", s.handleFileMap)
	mux.HandleFunc("POST /f/{id}/favorite", s.requireUser(s.handleFavorite))
	mux.HandleFunc("POST /f/{id}/rotate", s.requireUser(s.handleFileRotate))
	mux.HandleFunc("POST /f/{id}/rename", s.requireUser(s.handleFileRename))
	mux.HandleFunc("POST /f/{id}/description", s.requireUser(s.handleFileDescription))
	mux.HandleFunc("POST /f/{id}/visibility", s.requireUser(s.handleFileVisibility))
	mux.HandleFunc("POST /f/{id}/metadata", s.requireUser(s.handleFileMetadata))
	mux.HandleFunc("POST /f/{id}/location", s.requireUser(s.handleFileLocation))
	mux.HandleFunc("POST /f/{id}/delete", s.requireUser(s.handleFileDelete))
	mux.HandleFunc("POST /f/{id}/tags", s.requireUser(s.handleTagAdd))
	mux.HandleFunc("POST /f/{id}/tags/{tagID}/delete", s.requireUser(s.handleTagRemove))

	// Albums
	mux.HandleFunc("POST /reports", s.requireUser(s.handleReport))
	mux.HandleFunc("GET /moderation", s.requireModerator(s.handleModeration))
	mux.HandleFunc("GET /moderation/log", s.requireModerator(s.handleModerationLog))
	mux.HandleFunc("POST /moderation/reports/{id}/resolve", s.requireModerator(s.handleResolveReport))
	mux.HandleFunc("GET /albums", s.requireUser(s.handleAlbumsPage))
	mux.HandleFunc("POST /albums", s.requireUser(s.handleAlbumCreate))
	mux.HandleFunc("GET /a/{slug}", s.handleAlbumPage)
	mux.HandleFunc("GET /a/{slug}/discussion-return", s.requireUser(s.handleAlbumDiscussionReturn))
	mux.HandleFunc("POST /a/{slug}/discussion", s.requireUser(s.handleAlbumDiscussion))
	mux.HandleFunc("POST /a/{slug}/share", s.requireUser(s.handleAlbumShare))
	mux.HandleFunc("POST /a/{slug}/cover", s.requireUser(s.handleAlbumCover))
	mux.HandleFunc("POST /a/{slug}/links", s.requireUser(s.handleAlbumLinkCreate))
	mux.HandleFunc("POST /a/{slug}/links/{id}/revoke", s.requireUser(s.handleAlbumLinkRevoke))
	mux.HandleFunc("GET /share-links", s.requireUser(s.handleMemberShareLinks))
	mux.HandleFunc("POST /share-links/revoke-all", s.requireUser(s.handleMemberShareLinksRevokeAll))
	mux.HandleFunc("POST /share-links/{id}/revoke", s.requireUser(s.handleMemberShareLinkRevoke))
	// Share links: an album for somebody without an account, until it expires.
	mux.HandleFunc("GET /s/{code}", s.handleSharedAlbumAddress)
	mux.HandleFunc("GET /s/{code}/{$}", s.handleSharedAlbum)
	mux.HandleFunc("GET /s/{code}/view", s.handleSharedViewer)
	mux.HandleFunc("GET /s/{code}/summary", s.handleSharedSummary)
	mux.HandleFunc("GET /s/{code}/f/{id}/thumb", s.handleSharedThumb)
	mux.HandleFunc("GET /s/{code}/f/{id}/preview", s.handleSharedPreview)
	mux.HandleFunc("GET /s/{code}/f/{id}/raw", s.handleSharedRaw)
	mux.HandleFunc("GET /s/{code}/slideshow", s.handleSharedSlideshow)
	mux.HandleFunc("GET /s/{code}/download", s.handleSharedDownload)
	mux.HandleFunc("GET /a/{slug}/slideshow", s.handleAlbumSlideshow)
	mux.HandleFunc("GET /a/{slug}/download", s.requireUser(s.handleAlbumDownload))
	mux.HandleFunc("POST /a/{slug}/folkweave", s.requireUser(s.handleAlbumFolkweave))
	mux.HandleFunc("POST /a/{slug}/delete", s.requireUser(s.handleAlbumDelete))
	mux.HandleFunc("POST /a/{slug}/settings", s.requireUser(s.handleAlbumUpdate))
	mux.HandleFunc("POST /a/{slug}/files", s.requireUser(s.handleAlbumAddFiles))
	mux.HandleFunc("POST /a/{slug}/files/{fileID}/delete", s.requireUser(s.handleAlbumRemoveFile))

	// Tags
	mux.HandleFunc("GET /tags", s.handleTagsPage)
	mux.HandleFunc("GET /tags/{username}/{slug}", s.handleTagPage)

	// Share links
	mux.HandleFunc("GET /p/{id}", s.handleShortLink)

	mux.HandleFunc("GET /avatars/{id}", s.requireUser(s.handleAvatar))
	mux.HandleFunc("POST /settings/avatar", s.requireUser(s.handleAvatarSave))
	mux.HandleFunc("POST /settings/avatar-preference", s.requireUser(s.handleAvatarPreference))
	mux.HandleFunc("POST /admin/users/{id}/avatar/remove", s.requireAdmin(s.handleAdminAvatarRemove))
	// Account settings
	mux.HandleFunc("GET /members/{id}", s.requireUser(s.handleMemberProfile))
	mux.HandleFunc("GET /settings/profile", s.requireUser(s.handleProfileSettings))
	mux.HandleFunc("POST /settings/profile", s.requireUser(s.handleProfileSave))
	mux.HandleFunc("GET /settings/account", s.requireUser(s.handleAccountPage))
	// Shared Comfylib pages link to /account; Imvault keeps it at /settings/account.
	mux.HandleFunc("GET /account", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/settings/account", http.StatusSeeOther)
	})
	mux.HandleFunc("POST /settings/account/timezone", s.requireUser(s.handleTimezone))
	mux.HandleFunc("POST /settings/on-this-day", s.requireUser(s.handleOnThisDayPreference))
	mux.HandleFunc("GET /settings/account/export", s.requireUser(s.handleAccountExport))
	mux.HandleFunc("POST /settings/account/delete", s.requireUser(s.rateLimitLogins(s.handleAccountDelete)))
	mux.HandleFunc("POST /settings/account/identities/{id}/delete", s.requireUser(s.handleUnlinkIdentity))
	mux.HandleFunc("GET /settings/2fa", s.requireUser(s.handleTwoFactorPage))
	mux.HandleFunc("GET /settings/2fa/qr", s.requireUser(s.handleTwoFactorQR))
	mux.HandleFunc("POST /settings/2fa/begin", s.requireUser(s.handleTwoFactorBegin))
	mux.HandleFunc("POST /settings/2fa/confirm", s.requireUser(s.handleTwoFactorConfirm))
	mux.HandleFunc("POST /settings/2fa/disable", s.requireUser(s.rateLimitLogins(s.handleTwoFactorDisable)))
	mux.HandleFunc("POST /settings/2fa/recovery", s.requireUser(s.rateLimitLogins(s.handleTwoFactorRecovery)))
	mux.HandleFunc("GET /settings/password", s.requireUser(s.handleChangePasswordPage))
	mux.HandleFunc("POST /settings/password", s.requireUser(s.rateLimitLogins(s.handleChangePassword)))
	mux.HandleFunc("POST /settings/email", s.requireUser(s.rateLimitLogins(s.handleChangeEmail)))
	mux.HandleFunc("POST /settings/reauth", s.requireUser(s.handleReauthStart))
	mux.HandleFunc("GET /settings/api-keys", s.requireUser(s.handleAPIKeysPage))
	mux.HandleFunc("POST /settings/api-keys", s.requireUser(s.rateLimitLogins(s.handleAPIKeyCreate)))
	mux.HandleFunc("POST /settings/api-keys/{id}/delete", s.requireUser(s.handleAPIKeyDelete))

	// Admin. Everything here is instance-wide, so it is administrator-only.
	mux.HandleFunc("GET /admin/metrics", s.requireAdmin(s.handleAdminMetrics))
	mux.HandleFunc("GET /admin", s.requireAdmin(s.handleAdminDashboard))
	mux.HandleFunc("GET /admin/users", s.requireAdmin(s.handleAdminUsers))
	mux.HandleFunc("POST /admin/users/{id}/limits", s.requireAdmin(s.handleAdminSetLimits))
	mux.HandleFunc("POST /admin/users/{id}/disabled", s.requireAdmin(s.handleAdminSetDisabled))
	mux.HandleFunc("POST /admin/users/{id}/role", s.requireAdmin(s.handleAdminSetRole))
	mux.HandleFunc("POST /admin/users/{id}/invites", s.requireAdmin(s.handleAdminSetInvitePermission))
	mux.HandleFunc("POST /admin/users/{id}/delete", s.requireAdmin(s.handleAdminDeleteUser))
	mux.HandleFunc("POST /admin/users/{id}/reset", s.requireAdmin(s.handleAdminIssueReset))
	mux.HandleFunc("POST /admin/users/{id}/2fa", s.requireAdmin(s.handleAdminClearTwoFactor))
	mux.HandleFunc("GET /admin/mail", s.requireAdmin(s.handleAdminMail))
	mux.HandleFunc("POST /admin/mail/{id}/retry", s.requireAdmin(s.handleAdminRetryMail))
	mux.HandleFunc("POST /admin/mail/{id}/delete", s.requireAdmin(s.handleAdminDeleteMail))
	mux.HandleFunc("POST /admin/maintenance/storage", s.requireAdmin(s.handleAdminRecomputeStorage))
	mux.HandleFunc("POST /admin/maintenance/blobs", s.requireAdmin(s.handleAdminRecomputeBlobs))
	mux.HandleFunc("GET /admin/invites", s.requireAdmin(s.handleInvites))
	mux.HandleFunc("POST /admin/invites", s.requireAdmin(s.handleCreateInvite))
	mux.HandleFunc("POST /admin/invites/{id}/revoke", s.requireAdmin(s.handleRevokeInvite))
	mux.HandleFunc("GET /invites", s.requireInviter(s.handleInvites))
	mux.HandleFunc("POST /invites", s.requireInviter(s.handleCreateInvite))
	mux.HandleFunc("POST /invites/{id}/revoke", s.requireInviter(s.handleRevokeInvite))
	mux.HandleFunc("GET /admin/requests", s.requireAdmin(s.handleJoinRequests))
	mux.HandleFunc("POST /admin/requests", s.requireAdmin(s.handleJoinDecision))
	mux.HandleFunc("POST /admin/requests/limits", s.requireAdmin(s.handleJoinLimits))
	mux.HandleFunc("GET /admin/settings", s.requireAdmin(s.handleAdminSettings))
	mux.HandleFunc("POST /admin/settings", s.requireAdmin(s.handleAdminSaveSettings))
	mux.HandleFunc("POST /admin/settings/branding-assets", s.requireAdmin(s.handleAdminSaveBrandingAssets))
	mux.HandleFunc("POST /admin/settings/photo-search", s.requireAdmin(s.handleAdminPhotoSearch))
	mux.HandleFunc("POST /admin/settings/clear", s.requireAdmin(s.handleAdminClearSettings))
	mux.HandleFunc("GET /admin/share-links", s.requireAdmin(s.handleAdminShareLinks))
	mux.HandleFunc("POST /admin/share-links", s.requireAdmin(s.handleAdminShareLinksSwitch))
	mux.HandleFunc("POST /admin/share-links/joining", s.requireAdmin(s.handleAdminLinkPlaces))
	mux.HandleFunc("POST /admin/share-links/{id}/revoke", s.requireAdmin(s.handleAdminShareLinkRevoke))
	mux.HandleFunc("GET /admin/files", s.requireModerator(s.handleAdminFiles))
	mux.HandleFunc("POST /admin/files/{id}/delete", s.requireModerator(s.handleAdminDeleteFile))

	// Programmatic API. These authenticate with a bearer token rather than a
	// cookie, so they are exempt from CSRF and accept no session fallback.
	// Every route names the one scope a key needs for it; the router answers
	// 404 or 405 for anything not registered here.
	mux.Handle("/api/v1/", s.api)
	return mux
}

// apiRoutes registers every programmatic route on the scoped router. Reads
// need "read", the upload endpoint alone needs "upload", and everything that
// changes or removes data needs "write". The scope is chosen per route, not
// from the method.
func (s *Server) apiRoutes() *apiscope.Router {
	api := &apiscope.Router{
		Set:    apikeys.Scopes,
		Prefix: "/api/v1/",
		Realm:  "imvault",
		Bearer: apikeys.Bearer,
		Refuse: func(w http.ResponseWriter, _ *http.Request, refusal apiscope.Refusal) {
			writeAPIError(w, refusal.Status, refusal.Message)
		},
	}
	const read, upload, write = apikeys.ScopeRead, apikeys.ScopeUpload, apikeys.ScopeWrite

	api.HandleFunc("GET /api/v1/me", read, s.apiMe)
	api.HandleFunc("GET /api/v1/moments", read, s.apiMoments)
	api.HandleFunc("GET /api/v1/on-this-day", read, s.apiOnThisDay)

	api.HandleFunc("POST /api/v1/upload", upload, s.rateLimitUploads(s.apiUpload))

	api.HandleFunc("GET /api/v1/files", read, s.apiListFiles)
	api.HandleFunc("GET /api/v1/files/{id}", read, s.apiFile)
	api.HandleFunc("PATCH /api/v1/files/{id}", write, s.apiPatchFile)
	api.HandleFunc("DELETE /api/v1/files/{id}", write, s.apiDeleteFile)

	api.HandleFunc("POST /api/v1/files/{id}/tags", write, s.apiAddFileTag)
	api.HandleFunc("POST /api/v1/files/tags", write, s.apiBulkTags)
	api.HandleFunc("POST /api/v1/library/{action}", write, s.apiBulkLibrary)
	api.HandleFunc("GET /api/v1/trash", read, s.apiListTrash)
	api.HandleFunc("POST /api/v1/trash/{id}/restore", write, s.apiRestoreTrash)
	api.HandleFunc("DELETE /api/v1/trash/{id}", write, s.apiPurgeTrash)
	api.HandleFunc("DELETE /api/v1/files/{id}/tags/{tagRef}", write, s.apiRemoveFileTag)

	api.HandleFunc("GET /api/v1/albums", read, s.apiListAlbums)
	api.HandleFunc("POST /api/v1/albums", write, s.apiCreateAlbum)
	api.HandleFunc("GET /api/v1/albums/{ref}", read, s.apiGetAlbum)
	api.HandleFunc("GET /api/v1/albums/{ref}/preview", read, s.apiAlbumPreview)
	api.HandleFunc("GET /api/v1/albums/{ref}/collage", read, s.apiAlbumCollage)
	api.HandleFunc("PATCH /api/v1/albums/{ref}", write, s.apiPatchAlbum)
	api.HandleFunc("DELETE /api/v1/albums/{ref}", write, s.apiDeleteAlbum)
	api.HandleFunc("POST /api/v1/albums/{ref}/files", write, s.apiAddAlbumFiles)
	api.HandleFunc("DELETE /api/v1/albums/{ref}/files/{fileID}", write, s.apiRemoveAlbumFile)

	api.HandleFunc("GET /api/v1/tags", read, s.apiListTags)
	api.HandleFunc("GET /api/v1/search", read, s.apiSearch)
	api.HandleFunc("GET /api/v1/shared", read, s.apiShared)
	return api
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DB().PingContext(r.Context()); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	s.writeBody(w, []byte("ok"))
}
