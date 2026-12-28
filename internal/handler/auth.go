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
)

// AuthHandler handles login, logout, and session inspection endpoints.
type AuthHandler struct {
	authSvc      *auth.Service
	limiter      *auth.LoginRateLimiter
	cookieSecure bool
	trustProxy   bool
	logger       *slog.Logger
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
		authSvc:      authSvc,
		limiter:      limiter,
		cookieSecure: cookieSecure,
		trustProxy:   trustProxy,
		logger:       logger,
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
		SameSite: http.SameSiteLaxMode,
	})

	writeJSON(w, http.StatusOK, sessionResponse{
		Authenticated: true,
		Username:      sess.Username,
		CSRFToken:     sess.CSRFToken,
		ExpiresAt:     sess.ExpiresAt,
	})
}

// Logout handles POST /api/v1/auth/logout.
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(auth.SessionCookieName); err == nil && cookie.Value != "" {
		if delErr := h.authSvc.Logout(r.Context(), cookie.Value); delErr != nil {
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
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// Session handles GET /api/v1/auth/session.
func (h *AuthHandler) Session(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(auth.SessionCookieName)
	if err != nil || cookie.Value == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "not authenticated")
		return
	}
	sess, err := h.authSvc.ValidateSession(r.Context(), cookie.Value)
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
	if h.trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if ip := strings.TrimSpace(strings.Split(xff, ",")[0]); ip != "" {
				return ip
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			return xri
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
