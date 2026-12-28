// Package auth handles single-administrator authentication, password hashing,
// server-side session management, and CSRF token validation.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"

	"photo-vault/internal/store"
)

const (
	// SessionCookieName is the HTTP-only cookie storing the opaque session token.
	SessionCookieName = "pv_session"

	argon2Memory      uint32 = 32 * 1024 // 32 MiB — balanced for Raspberry Pi
	argon2Iterations  uint32 = 2
	argon2Parallelism uint8  = 1
	argon2SaltLength         = 16
	argon2KeyLength   uint32 = 32
)

// ErrInvalidCredentials is returned when username or password verification fails.
var ErrInvalidCredentials = errors.New("invalid credentials")

// ErrInvalidSession is returned when a session token is missing, unknown, or expired.
var ErrInvalidSession = errors.New("invalid or expired session")

// SessionInfo represents the active session exposed to handlers (never contains raw tokens).
type SessionInfo struct {
	Username  string
	CSRFToken string
	ExpiresAt time.Time
}

// Service provides authentication and session lifecycle operations.
type Service struct {
	store         *store.Store
	adminUsername string
	passwordHash  string
	sessionSecret []byte
	sessionTTL    time.Duration
	now           func() time.Time
}

// NewService creates a new authentication service.
func NewService(st *store.Store, adminUsername, passwordHash, sessionSecret string, sessionTTL time.Duration) *Service {
	return &Service{
		store:         st,
		adminUsername: adminUsername,
		passwordHash:  passwordHash,
		sessionSecret: []byte(sessionSecret),
		sessionTTL:    sessionTTL,
		now:           func() time.Time { return time.Now().UTC() },
	}
}

// SetClock overrides the time source (used in tests).
func (s *Service) SetClock(fn func() time.Time) {
	s.now = fn
}

// Login validates credentials and creates a new server-side session.
// It returns the opaque session token (for the HttpOnly cookie) and SessionInfo.
func (s *Service) Login(ctx context.Context, username, password string) (string, *SessionInfo, error) {
	userMatch := subtle.ConstantTimeCompare([]byte(username), []byte(s.adminUsername)) == 1
	passMatch, err := VerifyPassword(password, s.passwordHash)
	if err != nil {
		return "", nil, fmt.Errorf("verify password: %w", err)
	}
	if !userMatch || !passMatch {
		return "", nil, ErrInvalidCredentials
	}

	rawToken, err := randomToken(32)
	if err != nil {
		return "", nil, fmt.Errorf("generate session token: %w", err)
	}
	csrfToken, err := randomToken(32)
	if err != nil {
		return "", nil, fmt.Errorf("generate csrf token: %w", err)
	}

	now := s.now()
	expiresAt := now.Add(s.sessionTTL)
	sess := store.Session{
		TokenHash: s.hashToken(rawToken),
		Username:  s.adminUsername,
		CSRFToken: csrfToken,
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}
	if err := s.store.CreateSession(ctx, sess); err != nil {
		return "", nil, fmt.Errorf("store session: %w", err)
	}

	// Best-effort purge of expired sessions on login.
	_, _ = s.store.CleanupExpiredSessions(ctx, now)

	return rawToken, &SessionInfo{
		Username:  sess.Username,
		CSRFToken: sess.CSRFToken,
		ExpiresAt: sess.ExpiresAt,
	}, nil
}

// ValidateSession verifies the opaque session token and returns session info.
func (s *Service) ValidateSession(ctx context.Context, rawToken string) (*SessionInfo, error) {
	if rawToken == "" {
		return nil, ErrInvalidSession
	}
	sess, err := s.store.GetSession(ctx, s.hashToken(rawToken))
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrInvalidSession
	}
	if err != nil {
		return nil, fmt.Errorf("lookup session: %w", err)
	}
	if !s.now().Before(sess.ExpiresAt) {
		_ = s.store.DeleteSession(ctx, sess.TokenHash)
		return nil, ErrInvalidSession
	}
	return &SessionInfo{
		Username:  sess.Username,
		CSRFToken: sess.CSRFToken,
		ExpiresAt: sess.ExpiresAt,
	}, nil
}

// ValidateCSRF checks the presented CSRF token against the session's expected token in constant time.
func ValidateCSRF(expected, provided string) bool {
	if expected == "" || provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}

// Logout invalidates the session associated with rawToken.
func (s *Service) Logout(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	return s.store.DeleteSession(ctx, s.hashToken(rawToken))
}

// SessionTTL returns the configured session lifetime.
func (s *Service) SessionTTL() time.Duration {
	return s.sessionTTL
}

func (s *Service) hashToken(rawToken string) string {
	mac := hmac.New(sha256.New, s.sessionSecret)
	mac.Write([]byte(rawToken))
	return hex.EncodeToString(mac.Sum(nil))
}

func randomToken(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashPassword generates an Argon2id PHC string hash suitable for ADMIN_PASSWORD_HASH.
func HashPassword(password string) (string, error) {
	if password == "" {
		return "", errors.New("password must not be empty")
	}
	salt := make([]byte, argon2SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hash := argon2.IDKey([]byte(password), salt, argon2Iterations, argon2Memory, argon2Parallelism, argon2KeyLength)
	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(hash)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argon2Memory, argon2Iterations, argon2Parallelism, b64Salt, b64Hash), nil
}

// VerifyPassword verifies a plaintext password against an Argon2id or bcrypt hash.
func VerifyPassword(password, encodedHash string) (bool, error) {
	switch {
	case strings.HasPrefix(encodedHash, "$argon2id$"):
		return verifyArgon2id(password, encodedHash)
	case strings.HasPrefix(encodedHash, "$2a$"),
		strings.HasPrefix(encodedHash, "$2b$"),
		strings.HasPrefix(encodedHash, "$2y$"):
		err := bcrypt.CompareHashAndPassword([]byte(encodedHash), []byte(password))
		if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, nil
	default:
		return false, errors.New("unsupported password hash format")
	}
}

func verifyArgon2id(password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errors.New("malformed argon2id hash")
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errors.New("unsupported argon2id version")
	}
	var mem, iter uint32
	var par uint8
	for _, kv := range strings.Split(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return false, errors.New("malformed argon2id params")
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return false, errors.New("invalid argon2id param value")
		}
		switch k {
		case "m":
			mem = uint32(n)
		case "t":
			iter = uint32(n)
		case "p":
			par = uint8(n)
		default:
			return false, errors.New("unknown argon2id param")
		}
	}
	if mem == 0 || iter == 0 || par == 0 {
		return false, errors.New("invalid argon2id parameters")
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, errors.New("invalid argon2id salt encoding")
	}
	expectedHash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false, errors.New("invalid argon2id hash encoding")
	}
	computed := argon2.IDKey([]byte(password), salt, iter, mem, par, uint32(len(expectedHash)))
	return subtle.ConstantTimeCompare(computed, expectedHash) == 1, nil
}
