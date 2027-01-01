package gallery

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// CacheWarmStatus reports the state of the non-blocking startup rclone VFS cache warmer.
type CacheWarmStatus struct {
	State        string     `json:"state"` // "idle", "warming", "ready", "error"
	LastWarmedAt *time.Time `json:"lastWarmedAt,omitempty"`
	DurationMs   int64      `json:"durationMs,omitempty"`
	Attempts     int        `json:"attempts,omitempty"`
	LastError    string     `json:"lastError,omitempty"`
}

// CacheWarmerController is implemented by RcloneClient.
type CacheWarmerController interface {
	CheckAvailable(ctx context.Context) error
	WarmCache(ctx context.Context) error
}

// CacheWarmer pre-populates rclone's VFS directory cache in the background on startup
// so the first Immich scan or external library interaction after a restart is fast.
type CacheWarmer struct {
	rclone      CacheWarmerController
	logger      *slog.Logger
	retryDelays []time.Duration
	now         func() time.Time

	mu     sync.RWMutex
	status CacheWarmStatus
	doneCh chan struct{}
	once   sync.Once
}

// NewCacheWarmer creates a new startup CacheWarmer.
func NewCacheWarmer(rclone CacheWarmerController, logger *slog.Logger) *CacheWarmer {
	if logger == nil {
		logger = slog.Default()
	}
	return &CacheWarmer{
		rclone: rclone,
		logger: logger,
		retryDelays: []time.Duration{
			0,
			5 * time.Second,
			15 * time.Second,
			30 * time.Second,
		},
		now:    func() time.Time { return time.Now().UTC() },
		status: CacheWarmStatus{State: "idle"},
		doneCh: make(chan struct{}),
	}
}

// Start launches the non-blocking startup cache warm goroutine.
func (w *CacheWarmer) Start(ctx context.Context) {
	w.once.Do(func() {
		go w.run(ctx)
	})
}

// Status returns a snapshot of the current cache warm state.
func (w *CacheWarmer) Status() CacheWarmStatus {
	w.mu.RLock()
	defer w.mu.RUnlock()
	cp := w.status
	cp.LastWarmedAt = cloneTime(w.status.LastWarmedAt)
	return cp
}

// Wait blocks until the startup warm routine finishes or ctx expires.
func (w *CacheWarmer) Wait(ctx context.Context) {
	select {
	case <-w.doneCh:
	case <-ctx.Done():
	}
}

func (w *CacheWarmer) run(ctx context.Context) {
	defer close(w.doneCh)
	if w.rclone == nil {
		return
	}

	w.mu.Lock()
	w.status.State = "warming"
	w.status.LastError = ""
	w.mu.Unlock()

	delays := w.retryDelays
	if len(delays) == 0 {
		delays = []time.Duration{0}
	}

	for attempt, delay := range delays {
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		if ctx.Err() != nil {
			return
		}

		start := w.now()
		w.mu.Lock()
		w.status.State = "warming"
		w.status.Attempts = attempt + 1
		w.mu.Unlock()

		checkCtx, cancelCheck := context.WithTimeout(ctx, 15*time.Second)
		err := w.rclone.CheckAvailable(checkCtx)
		cancelCheck()
		if err == nil {
			warmCtx, cancelWarm := context.WithTimeout(ctx, 3*time.Minute)
			err = w.rclone.WarmCache(warmCtx)
			cancelWarm()
		}

		dur := w.now().Sub(start)
		if err == nil {
			now := w.now()
			w.mu.Lock()
			w.status.State = "ready"
			w.status.LastWarmedAt = &now
			w.status.DurationMs = dur.Milliseconds()
			w.status.LastError = ""
			w.mu.Unlock()
			w.logger.Info("rclone VFS cache warmed on startup",
				slog.Int("attempts", attempt+1),
				slog.Duration("duration", dur),
			)
			return
		}

		w.mu.Lock()
		w.status.LastError = err.Error()
		if attempt == len(delays)-1 {
			w.status.State = "error"
		}
		w.mu.Unlock()
		w.logger.Warn("rclone VFS cache warm attempt failed",
			slog.Int("attempt", attempt+1),
			slog.Int("max_attempts", len(delays)),
			slog.Duration("duration", dur),
			slog.String("error", err.Error()),
		)
	}
}
