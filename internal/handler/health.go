package handler

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// ReadinessChecker verifies lightweight readiness dependencies.
type ReadinessChecker func(ctx context.Context) error

// HealthHandler serves /healthz and /readyz with cached external connectivity checks
// to avoid hammering Cloudflare R2 on every probe.
type HealthHandler struct {
	checkDB  ReadinessChecker
	checkR2  ReadinessChecker
	cacheTTL time.Duration

	mu        sync.Mutex
	r2Checked time.Time
	r2Err     error
}

// NewHealthHandler constructs a HealthHandler.
func NewHealthHandler(checkDB, checkR2 ReadinessChecker, cacheTTL time.Duration) *HealthHandler {
	if cacheTTL <= 0 {
		cacheTTL = 2 * time.Minute
	}
	return &HealthHandler{
		checkDB:  checkDB,
		checkR2:  checkR2,
		cacheTTL: cacheTTL,
	}
}

// Healthz handles GET /healthz (process liveness only; zero external calls).
func (h *HealthHandler) Healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// Readyz handles GET /readyz (checks DB and caches R2 connectivity check results).
func (h *HealthHandler) Readyz(w http.ResponseWriter, r *http.Request) {
	if h.checkDB != nil {
		if err := h.checkDB(r.Context()); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "not_ready",
				"reason": "database unavailable",
			})
			return
		}
	}

	if h.checkR2 != nil {
		if err := h.cachedR2Check(r.Context()); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "not_ready",
				"reason": "storage connectivity check failed",
			})
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (h *HealthHandler) cachedR2Check(ctx context.Context) error {
	h.mu.Lock()
	if !h.r2Checked.IsZero() && time.Since(h.r2Checked) < h.cacheTTL {
		err := h.r2Err
		h.mu.Unlock()
		return err
	}
	h.mu.Unlock()

	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := h.checkR2(checkCtx)

	h.mu.Lock()
	h.r2Checked = time.Now()
	h.r2Err = err
	h.mu.Unlock()
	return err
}
