package auth

import (
	"sync"
	"time"
)

const maxLimiterEntries = 4096

type attemptEntry struct {
	failures    int
	windowStart time.Time
}

// LoginRateLimiter tracks failed login attempts per client key within a fixed window.
type LoginRateLimiter struct {
	mu          sync.Mutex
	maxAttempts int
	window      time.Duration
	entries     map[string]attemptEntry
	now         func() time.Time
}

// NewLoginRateLimiter returns a bounded in-memory rate limiter.
func NewLoginRateLimiter(maxAttempts int, window time.Duration) *LoginRateLimiter {
	return &LoginRateLimiter{
		maxAttempts: maxAttempts,
		window:      window,
		entries:     make(map[string]attemptEntry),
		now:         func() time.Time { return time.Now().UTC() },
	}
}

// SetClock overrides the time source (used in tests).
func (l *LoginRateLimiter) SetClock(fn func() time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.now = fn
}

// Allow reports whether key may attempt a login right now and returns retry-after duration if blocked.
func (l *LoginRateLimiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	entry, ok := l.entries[key]
	if !ok {
		return true, 0
	}
	if now.Sub(entry.windowStart) >= l.window {
		delete(l.entries, key)
		return true, 0
	}
	if entry.failures >= l.maxAttempts {
		retryAfter := l.window - now.Sub(entry.windowStart)
		if retryAfter < 0 {
			retryAfter = 0
		}
		return false, retryAfter
	}
	return true, 0
}

// RecordFailure records a failed login attempt for key.
func (l *LoginRateLimiter) RecordFailure(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if len(l.entries) >= maxLimiterEntries {
		l.evictExpiredLocked(now)
		// If still full, clear oldest entries to keep memory strictly bounded.
		if len(l.entries) >= maxLimiterEntries {
			for k := range l.entries {
				delete(l.entries, k)
				if len(l.entries) < maxLimiterEntries/2 {
					break
				}
			}
		}
	}

	entry, ok := l.entries[key]
	if !ok || now.Sub(entry.windowStart) >= l.window {
		l.entries[key] = attemptEntry{failures: 1, windowStart: now}
		return
	}
	entry.failures++
	l.entries[key] = entry
}

// Reset clears failure tracking for key after a successful login.
func (l *LoginRateLimiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

func (l *LoginRateLimiter) evictExpiredLocked(now time.Time) {
	for k, e := range l.entries {
		if now.Sub(e.windowStart) >= l.window {
			delete(l.entries, k)
		}
	}
}
