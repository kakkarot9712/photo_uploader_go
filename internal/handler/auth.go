package handler

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"photo-vault/internal/auth"
	"photo-vault/internal/middleware"
)

// AuthHandler handles login, logout, and session inspection endpoints.
type AuthHandler struct {
	authSvc        *auth.Service
	limiter        *auth.LoginRateLimiter
	cookieSecure   bool
	cookieSameSite http.SameSite
	trustProxy     bool
	logger         *slog.Logger
}

// NewAuthHandler constructs a new AuthHandler.
func NewAuthHandler(
	authSvc *auth.Service,
	limiter *auth.LoginRateLimiter,
	cookieSecure bool,
	trustProxy bool,
	logger *slog.Logger,
) *AuthHandler {
	return &AuthHandler{
		authSvc:        authSvc,
		limiter:        limiter,
		cookieSecure:   cookieSecure,
		cookieSameSite: http.SameSiteLaxMode,
		trustProxy:     trustProxy,
		logger:         logger,
	}
}

// SetCookieSameSite configures the SameSite attribute for the session cookie.
func (h *AuthHandler) SetCookieSameSite(mode string) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "strict":
		h.cookieSameSite = http.SameSiteStrictMode
	case "none":
		h.cookieSameSite = http.SameSiteNoneMode
	default:
		h.cookieSameSite = http.SameSiteLaxMode
	}
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type sessionResponse struct {
	Authenticated bool      `json:"authenticated"`
	Username      string    `json:"username"`
	CSRFToken     string    `json:"csrfToken"`
	ExpiresAt     time.Time `json:"expiresAt"`
	SessionToken  string    `json:"sessionToken,omitempty"`
}

// Login handles POST /api/v1/auth/login.
func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	clientIP := h.clientIP(r)
	if allowed, retryAfter := h.limiter.Allow(clientIP); !allowed {
		secs := int(retryAfter.Seconds())
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many failed login attempts; please try again later")
		return
	}

	var req loginRequest
	if err := decodeJSON(r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid login request body")
		return
	}
	if req.Username == "" || req.Password == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "username and password are required")
		return
	}

	rawToken, sess, err := h.authSvc.Login(r.Context(), req.Username, req.Password)
	if errors.Is(err, auth.ErrInvalidCredentials) {
		h.limiter.RecordFailure(clientIP)
		h.logger.Warn("failed login attempt", slog.String("client_ip", clientIP))
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "invalid username or password")
		return
	}
	if err != nil {
		h.logger.Error("login error", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to complete login")
		return
	}

	h.limiter.Reset(clientIP)
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    rawToken,
		Path:     "/",
		Expires:  sess.ExpiresAt,
		MaxAge:   int(h.authSvc.SessionTTL().Seconds()),
		HttpOnly: true,
		Secure:   h.cookieSecure,
		SameSite: h.cookieSameSite,
	})

	resp := sessionResponse{
		Authenticated: true,
		Username:      sess.Username,
		CSRFToken:     sess.CSRFToken,
		ExpiresAt:     sess.ExpiresAt,
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Auth-Mode")), "bearer") {
		resp.SessionToken = rawToken
	}

	writeJSON(w, http.StatusOK, resp)
}

// Logout handles POST /api/v1/auth/logout.
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	if token := middleware.ExtractSessionToken(r); token != "" {
		if delErr := h.authSvc.Logout(r.Context(), token); delErr != nil {
			h.logger.Error("logout error", slog.String("error", delErr.Error()))
			writeError(w, http.StatusInternalServerError, "internal_error", "unable to logout")
			return
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		Secure:   h.cookieSecure,
		SameSite: h.cookieSameSite,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// Session handles GET /api/v1/auth/session.
func (h *AuthHandler) Session(w http.ResponseWriter, r *http.Request) {
	token := middleware.ExtractSessionToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "not authenticated")
		return
	}
	sess, err := h.authSvc.ValidateSession(r.Context(), token)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired session")
		return
	}
	writeJSON(w, http.StatusOK, sessionResponse{
		Authenticated: true,
		Username:      sess.Username,
		CSRFToken:     sess.CSRFToken,
		ExpiresAt:     sess.ExpiresAt,
	})
}

func (h *AuthHandler) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if h.trustProxy && isTrustedProxyIP(host) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if ip := strings.TrimSpace(strings.Split(xff, ",")[0]); ip != "" {
				return ip
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			return xri
		}
	}
	return host
}

func isTrustedProxyIP(host string) bool {
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}
