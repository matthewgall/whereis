package server

import (
	"net/http"
	"strings"
	"time"
)

const (
	sessionCookieName = "whereis_session"
	sessionLifetime   = 24 * time.Hour
)

func (s *Server) setSessionCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   s.cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

func sessionFromRequest(r *http.Request) string {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func bearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if strings.HasPrefix(auth, prefix) {
		return strings.TrimSpace(auth[len(prefix):])
	}
	return ""
}

// deviceToken extracts a device credential token from a request. It checks
// (in order): Bearer token header and the `token` query parameter.
func deviceToken(r *http.Request) string {
	if t := bearerToken(r); t != "" {
		return t
	}
	if t := r.URL.Query().Get("token"); t != "" {
		return t
	}
	return ""
}

// requireAdmin ensures the request is authenticated as an admin.
// HTML admin pages are redirected to /admin/login; API endpoints return 401.
func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := sessionFromRequest(r)
		if token == "" {
			s.adminAuthFailed(w, r)
			return
		}
		sess, err := s.store.GetSession(r.Context(), token)
		if err != nil {
			// Clear the invalid cookie before redirecting.
			s.clearSessionCookie(w)
			s.adminAuthFailed(w, r)
			return
		}
		r = r.WithContext(withUsername(r.Context(), sess.Username))
		next(w, r)
	}
}

// isAdmin returns true if the request presents a valid admin session.
// It does not write to the response.
func (s *Server) isAdmin(r *http.Request) bool {
	token := sessionFromRequest(r)
	if token == "" {
		return false
	}
	_, err := s.store.GetSession(r.Context(), token)
	return err == nil
}

// csrfProtected wraps handlers that mutate state. It validates the
// X-CSRF-Token header against the session's stored CSRF token.
func (s *Server) csrfProtected(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Safe methods do not require CSRF protection.
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
			next(w, r)
			return
		}

		token := sessionFromRequest(r)
		if token == "" {
			s.adminAuthFailed(w, r)
			return
		}
		sess, err := s.store.GetSession(r.Context(), token)
		if err != nil {
			s.clearSessionCookie(w)
			s.adminAuthFailed(w, r)
			return
		}

		csrf := r.Header.Get("X-CSRF-Token")
		if csrf == "" {
			csrf = r.PostFormValue("csrf_token")
		}
		if csrf != sess.CSRFToken {
			http.Error(w, "invalid csrf token", http.StatusForbidden)
			return
		}

		next(w, r)
	}
}

// adminAuthFailed sends 401 for API requests and redirects HTML pages to login.
func (s *Server) adminAuthFailed(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// requireDeviceAuth validates a device token and attaches the credential.
func (s *Server) requireDeviceAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rawToken := deviceToken(r)
		if rawToken == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		cred, err := s.store.FindDeviceCredentialByToken(r.Context(), rawToken)
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if err := s.store.TouchDeviceCredential(r.Context(), cred.ID); err != nil {
			s.logger.Warn("failed to touch credential", "error", err)
		}
		r = r.WithContext(withCredential(r.Context(), cred))
		next(w, r)
	}
}

func tokenFromRequest(r *http.Request) string {
	if t := r.URL.Query().Get("token"); t != "" {
		return t
	}
	return deviceToken(r)
}
