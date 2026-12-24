// Package server provides the HTTP handlers and routing.
package server

import (
	"log/slog"
	"net/http"

	"whereis.gall.family/internal/config"
	"whereis.gall.family/internal/ratelimit"
	"whereis.gall.family/internal/store"
	"whereis.gall.family/internal/templates"
	"whereis.gall.family/internal/update"
)

// Server holds dependencies and HTTP handlers.
type Server struct {
	store       *store.Store
	cfg         config.Config
	templates   *templates.Templates
	broadcaster *Broadcaster
	update      *update.Client
	logger      *slog.Logger
}

// NewServer wires up routes and templates.
func NewServer(db *store.Store, cfg config.Config) (http.Handler, error) {
	tmpl, err := templates.Load()
	if err != nil {
		return nil, err
	}

	loginLimiter := ratelimit.New(cfg.RateLimit.Login.Rate, cfg.RateLimit.Login.Burst)
	if err := loginLimiter.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		return nil, err
	}
	ingestLimiter := ratelimit.New(cfg.RateLimit.Ingest.Rate, cfg.RateLimit.Ingest.Burst)
	if err := ingestLimiter.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		return nil, err
	}

	s := &Server{
		store:       db,
		cfg:         cfg,
		templates:   tmpl,
		broadcaster: NewBroadcaster(),
		update:      update.NewClient(),
		logger:      slog.Default(),
	}

	mux := http.NewServeMux()

	public := func(h http.HandlerFunc) http.HandlerFunc {
		if s.cfg.PublicMapRequiresAuth {
			return s.requireAdmin(h)
		}
		return h
	}

	// Public map view (optionally requires admin login).
	mux.HandleFunc("GET /{$}", public(s.handleIndex))
	mux.HandleFunc("GET /api/locations", public(s.handleAPILocations))
	mux.HandleFunc("GET /api/events", public(s.handleEvents))
	mux.HandleFunc("GET /healthz", s.handleHealthz)

	// Ingestion endpoints (device-token authenticated), rate-limited per IP.
	mux.Handle("POST /api/v1/owntracks", ingestLimiter.Middleware(http.HandlerFunc(s.requireDeviceAuth(s.handleOwnTracks))))
	mux.Handle("POST /api/v1/traccar", ingestLimiter.Middleware(http.HandlerFunc(s.handleTraccar)))
	mux.Handle("POST /api/v1/webhook/{personID}", ingestLimiter.Middleware(http.HandlerFunc(s.handleWebhook)))

	// Home Assistant read endpoint (static bearer token or admin session).
	mux.Handle("GET /api/ha/people", ingestLimiter.Middleware(http.HandlerFunc(s.handleAPIHAStatus)))

	// Admin login page, rate-limited per IP.
	mux.Handle("GET /admin/login", loginLimiter.Middleware(http.HandlerFunc(s.handleLoginPage)))
	mux.Handle("POST /admin/login", loginLimiter.Middleware(http.HandlerFunc(s.handleLogin)))

	// Admin UI and API (session authenticated).
	// Mutating endpoints are additionally protected by CSRF tokens.
	mux.HandleFunc("POST /admin/logout", s.requireAdmin(s.csrfProtected(s.handleLogout)))
	mux.HandleFunc("GET /admin", s.requireAdmin(s.handleAdminPage))
	mux.HandleFunc("GET /admin/", s.requireAdmin(s.handleAdminPage))

	mux.HandleFunc("GET /api/admin/people", s.requireAdmin(s.handleAPIListPeople))
	mux.HandleFunc("POST /api/admin/people", s.requireAdmin(s.csrfProtected(s.handleAPICreatePerson)))
	mux.HandleFunc("PATCH /api/admin/people/{id}", s.requireAdmin(s.csrfProtected(s.handleAPIUpdatePerson)))
	mux.HandleFunc("DELETE /api/admin/people/{id}", s.requireAdmin(s.csrfProtected(s.handleAPIDeletePerson)))
	mux.HandleFunc("GET /api/admin/people/{id}/history", s.requireAdmin(s.handleAPIPersonHistory))
	mux.HandleFunc("GET /api/admin/locations", s.requireAdmin(s.handleAPIPerCredentialLocations))

	mux.HandleFunc("GET /api/admin/credentials", s.requireAdmin(s.handleAPIListCredentials))
	mux.HandleFunc("POST /api/admin/credentials", s.requireAdmin(s.csrfProtected(s.handleAPICreateCredential)))
	mux.HandleFunc("PATCH /api/admin/credentials/{id}", s.requireAdmin(s.csrfProtected(s.handleAPIUpdateCredential)))
	mux.HandleFunc("DELETE /api/admin/credentials/{id}", s.requireAdmin(s.csrfProtected(s.handleAPIDeleteCredential)))
	mux.HandleFunc("GET /api/admin/credentials/{id}/test-logs", s.requireAdmin(s.handleAPIGetTestLogs))

	mux.HandleFunc("GET /api/admin/admins", s.requireAdmin(s.handleAPIListAdmins))
	mux.HandleFunc("POST /api/admin/admins", s.requireAdmin(s.csrfProtected(s.handleAPICreateAdmin)))
	mux.HandleFunc("PATCH /api/admin/admins/{id}", s.requireAdmin(s.csrfProtected(s.handleAPIUpdateAdmin)))
	mux.HandleFunc("DELETE /api/admin/admins/{id}", s.requireAdmin(s.csrfProtected(s.handleAPIDeleteAdmin)))

	// Optional unauthenticated request bin for exploring unknown clients.
	if s.cfg.RequestBinEnabled {
		mux.Handle("/api/v1/bin/{path...}", ingestLimiter.Middleware(http.HandlerFunc(s.handleRequestBin)))
		mux.HandleFunc("GET /api/admin/request-bin", s.requireAdmin(s.handleAPIListRequestBin))
		mux.HandleFunc("DELETE /api/admin/request-bin", s.requireAdmin(s.csrfProtected(s.handleAPIDeleteRequestBin)))
	}

	// Self-update (opt-in): check + apply from GitHub releases.
	if s.cfg.UpdateEnabled {
		mux.HandleFunc("GET /api/admin/update/status", s.requireAdmin(s.handleAPIUpdateStatus))
		mux.HandleFunc("POST /api/admin/update/apply", s.requireAdmin(s.csrfProtected(s.handleAPIUpdateApply)))
	}

	return s.recovery(s.logging(s.securityHeaders(mux))), nil
}
