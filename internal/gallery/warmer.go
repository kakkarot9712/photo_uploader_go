package gallery

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// CacheWarmStatus reports the state of the non-blocking rclone VFS cache warmer.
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
// and on explicit manual request so Immich scans and external library interactions are fast.
type CacheWarmer struct {
	rclone      CacheWarmerController
	logger      *slog.Logger
	retryDelays []time.Duration
	now         func() time.Time

	mu       sync.RWMutex
	baseCtx  context.Context
	status   CacheWarmStatus
	running  bool
	onChange func()
	doneCh   chan struct{}
	once     sync.Once
}

// NewCacheWarmer creates a new CacheWarmer.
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
		now:     func() time.Time { return time.Now().UTC() },
		baseCtx: context.Background(),
		status:  CacheWarmStatus{State: "idle"},
		doneCh:  make(chan struct{}),
	}
}

// SetOnStatusChange registers an optional callback invoked whenever the cache warm state changes
// (used to broadcast live updates over the dashboard WebSocket).
func (w *CacheWarmer) SetOnStatusChange(fn func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.onChange = fn
}

// Start launches the non-blocking startup cache warm goroutine and stores ctx for manual triggers.
func (w *CacheWarmer) Start(ctx context.Context) {
	w.mu.Lock()
	if ctx != nil {
		w.baseCtx = ctx
	}
	w.mu.Unlock()
	w.once.Do(func() {
		w.mu.Lock()
		if w.rclone == nil {
			w.mu.Unlock()
			close(w.doneCh)
			return
		}
		w.running = true
		w.status.State = "warming"
		w.status.LastError = ""
		w.mu.Unlock()
		w.notifyChange()
		go w.run(ctx, w.retryDelays, true)
	})
}

// Trigger starts a manual background rclone VFS cache warm-up if one is not already running.
// Returns (true, status) when newly started, or (false, status) if already in progress.
func (w *CacheWarmer) Trigger() (bool, CacheWarmStatus) {
	w.mu.Lock()
	if w.running {
		cp := w.status
		cp.LastWarmedAt = cloneTime(w.status.LastWarmedAt)
		w.mu.Unlock()
		return false, cp
	}
	if w.rclone == nil {
		w.status.State = "error"
		w.status.LastError = "rclone client is not configured"
		cp := w.status
		cp.LastWarmedAt = cloneTime(w.status.LastWarmedAt)
		w.mu.Unlock()
		return false, cp
	}
	ctx := w.baseCtx
	w.running = true
	w.status.State = "warming"
	w.status.LastError = ""
	cp := w.status
	cp.LastWarmedAt = cloneTime(w.status.LastWarmedAt)
	w.mu.Unlock()

	w.notifyChange()
	go w.run(ctx, []time.Duration{0}, false)
	return true, cp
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

func (w *CacheWarmer) notifyChange() {
	w.mu.RLock()
	cb := w.onChange
	w.mu.RUnlock()
	if cb != nil {
		cb()
	}
}

func (w *CacheWarmer) run(ctx context.Context, delays []time.Duration, closeDone bool) {
	defer func() {
		w.mu.Lock()
		w.running = false
		w.mu.Unlock()
		if closeDone {
			close(w.doneCh)
		}
		w.notifyChange()
	}()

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
			w.logger.Info("rclone VFS cache warmed",
				slog.Bool("startup", closeDone),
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
			slog.Bool("startup", closeDone),
			slog.Int("attempt", attempt+1),
			slog.Int("max_attempts", len(delays)),
			slog.Duration("duration", dur),
			slog.String("error", err.Error()),
		)
	}
}
