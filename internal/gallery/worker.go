package gallery

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"photo-vault/internal/store"
)

var defaultDateFolderRe = regexp.MustCompile(`^\d{4}/\d{2}$`)

// AlbumSyncer is optionally implemented by ImmichController backends that can
// mirror R2 folder prefixes into Immich albums via Immich's REST API.
type AlbumSyncer interface {
	ListAlbums(ctx context.Context) ([]ImmichAlbum, error)
	CreateAlbum(ctx context.Context, name string) (*ImmichAlbum, error)
	AddAssetsToAlbum(ctx context.Context, albumID string, assetIDs []string) error
	FindAssetIDByObjectKey(ctx context.Context, objectKey string) (string, error)
}

// RcloneController defines the rclone operations needed by the sync worker.
type RcloneController interface {
	CheckAvailable(ctx context.Context) error
	Forget(ctx context.Context, objectKeys []string) error
	Refresh(ctx context.Context, objectKeys []string) error
	ConfirmPathState(ctx context.Context, objectKey string, expectExists bool) error
}

// ImmichController defines the Immich operations needed by the sync worker.
type ImmichController interface {
	ScanLibrary(ctx context.Context) error
	IsLibraryScanRunning(ctx context.Context) (running bool, supported bool, err error)
}

// StatusSnapshot is returned by GET /api/v1/gallery/status.
type StatusSnapshot struct {
	Pending             bool       `json:"pending"`
	SyncInProgress      bool       `json:"syncInProgress"`
	PendingReason       string     `json:"pendingReason,omitempty"`
	LastScanRequestedAt *time.Time `json:"lastScanRequestedAt,omitempty"`
	LastScanCompletedAt *time.Time `json:"lastScanCompletedAt,omitempty"`
	LastError           string     `json:"lastError,omitempty"`
	ConsecutiveFailures int        `json:"consecutiveFailures"`
	NextAttemptAt       *time.Time `json:"nextAttemptAt,omitempty"`
}

// Worker debounces, coalesces, persists, and retries gallery refresh requests.
type Worker struct {
	store           *store.Store
	rclone          RcloneController
	immich          ImmichController
	logger          *slog.Logger
	debounce        time.Duration
	minScanCooldown time.Duration
	maxScanWait     time.Duration
	baseRetry       time.Duration
	maxRetry        time.Duration
	r2Prefix        string
	albumSyncDelays []time.Duration
	now             func() time.Time

	mu                    sync.Mutex
	state                 store.GallerySyncState
	pendingSince          time.Time
	syncInProgress        bool
	wakeCh                chan struct{}
	stopOnce              sync.Once
	stopCh                chan struct{}
	doneCh                chan struct{}
	albumWG               sync.WaitGroup
	albumMu               sync.Mutex
	albumIDs              map[string]string
	pendingAlbums         map[string][]string
	albumDelays           []time.Duration
	albumScanMaxWait      time.Duration
	albumScanPollInterval time.Duration
	albumScanStartedAt    time.Time
	albumWaitingOnScan    bool
	albumRetryAttempt     int
	albumGeneration       uint64
	albumNextAttemptAt    time.Time
	albumRunning          bool
	albumWakeCh           chan struct{}
	started               bool
}

// NewWorker creates a new background gallery sync worker.
func NewWorker(
	st *store.Store,
	rclone RcloneController,
	immich ImmichController,
	logger *slog.Logger,
	debounce time.Duration,
) *Worker {
	return &Worker{
		store:     st,
		rclone:    rclone,
		immich:    immich,
		logger:    logger,
		debounce:  debounce,
		baseRetry: 5 * time.Second,
		maxRetry:  15 * time.Minute,
		// Default retry window covers ~15 minutes after upload/scan because Immich
		// external-library scans over rclone mounts can take 5+ minutes on low-power hardware.
		albumSyncDelays: []time.Duration{
			0,
			15 * time.Second,
			30 * time.Second,
			45 * time.Second,
			60 * time.Second,
			60 * time.Second,
			90 * time.Second,
			120 * time.Second,
			120 * time.Second,
			120 * time.Second,
			120 * time.Second,
			120 * time.Second,
		},
		albumScanMaxWait:      30 * time.Minute,
		albumScanPollInterval: 30 * time.Second,
		now:                   func() time.Time { return time.Now().UTC() },
		wakeCh:                make(chan struct{}, 1),
		albumWakeCh:           make(chan struct{}, 1),
		stopCh:                make(chan struct{}),
		doneCh:                make(chan struct{}),
	}
}

// SetR2Prefix configures the bucket prefix stripped when deriving Immich album names from object keys.
func (w *Worker) SetR2Prefix(prefix string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := strings.Trim(strings.TrimSpace(prefix), "/")
	if p != "" {
		p += "/"
	}
	w.r2Prefix = p
}

// SetAlbumSyncDelays overrides retry delays used while waiting for Immich to index newly scanned assets.
func (w *Worker) SetAlbumSyncDelays(delays []time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.albumSyncDelays = append([]time.Duration(nil), delays...)
}

// SetScanCoalesceBounds configures a minimum cooldown between consecutive debounced
// Immich scans and a maximum wait before flushing a continuous upload burst.
// Manual TriggerNow requests bypass both debounce and cooldown.
func (w *Worker) SetScanCoalesceBounds(minCooldown, maxWait time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if minCooldown < 0 {
		minCooldown = 0
	}
	if maxWait < 0 {
		maxWait = 0
	}
	w.minScanCooldown = minCooldown
	w.maxScanWait = maxWait
}

// SetRetryBounds overrides backoff bounds (used in tests).
func (w *Worker) SetRetryBounds(base, max time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.baseRetry = base
	w.maxRetry = max
}

// SetClock overrides the time source (used in tests).
func (w *Worker) SetClock(fn func() time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.now = fn
}

// Start loads persisted sync state from SQLite and launches the worker goroutine.
func (w *Worker) Start(ctx context.Context) error {
	st, err := w.store.GetGallerySyncState(ctx)
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.state = *st
	w.started = true
	w.mu.Unlock()

	go w.loop(ctx)
	return nil
}

// Stop signals the worker to shut down gracefully and waits for it to finish.
func (w *Worker) Stop(ctx context.Context) {
	w.stopOnce.Do(func() {
		close(w.stopCh)
	})
	w.mu.Lock()
	started := w.started
	w.mu.Unlock()
	if !started {
		return
	}
	select {
	case <-w.doneCh:
	case <-ctx.Done():
	}
	albumDone := make(chan struct{})
	go func() {
		w.albumWG.Wait()
		close(albumDone)
	}()
	select {
	case <-albumDone:
	case <-ctx.Done():
	}
}

// RequestSync schedules a debounced gallery sync, coalescing repeated requests.
func (w *Worker) RequestSync(ctx context.Context, reason string, affectedKeys []string) error {
	return w.enqueue(ctx, reason, affectedKeys, w.debounce)
}

// TriggerNow schedules an immediate gallery sync (bypasses debounce delay).
func (w *Worker) TriggerNow(ctx context.Context, reason string) error {
	return w.enqueue(ctx, reason, nil, 0)
}

// Status returns a snapshot of the current gallery synchronization state.
func (w *Worker) Status() StatusSnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	return StatusSnapshot{
		Pending:             w.state.Pending,
		SyncInProgress:      w.syncInProgress,
		PendingReason:       w.state.PendingReason,
		LastScanRequestedAt: cloneTime(w.state.LastScanRequestedAt),
		LastScanCompletedAt: cloneTime(w.state.LastScanCompletedAt),
		LastError:           w.state.LastError,
		ConsecutiveFailures: w.state.ConsecutiveFailures,
		NextAttemptAt:       cloneTime(w.state.NextAttemptAt),
	}
}

func (w *Worker) enqueue(ctx context.Context, reason string, affectedKeys []string, delay time.Duration) error {
	w.mu.Lock()
	now := w.now()
	wasPending := w.state.Pending
	if !wasPending || w.pendingSince.IsZero() {
		w.pendingSince = now
	}
	w.state.Pending = true
	if reason != "" {
		w.state.PendingReason = reason
	}
	w.state.AffectedPaths = mergePaths(w.state.AffectedPaths, affectedKeys)
	w.state.LastScanRequestedAt = &now

	if delay == 0 {
		// Immediate manual trigger bypasses debounce and cooldown.
		next := now
		w.state.NextAttemptAt = &next
	} else {
		candidate := now.Add(delay)
		var cooldownReady time.Time
		if w.minScanCooldown > 0 && w.state.LastScanCompletedAt != nil {
			cooldownReady = w.state.LastScanCompletedAt.Add(w.minScanCooldown)
		}
		if w.maxScanWait > 0 {
			maxDue := w.pendingSince.Add(w.maxScanWait)
			if candidate.After(maxDue) {
				candidate = maxDue
			}
		}
		// Never fire a debounced scan before the minimum cooldown has elapsed.
		if !cooldownReady.IsZero() && candidate.Before(cooldownReady) {
			candidate = cooldownReady
		}
		if w.state.NextAttemptAt == nil || candidate.After(*w.state.NextAttemptAt) {
			w.state.NextAttemptAt = &candidate
		}
	}
	w.state.UpdatedAt = now
	snapshot := w.state
	w.mu.Unlock()

	if err := w.store.SaveGallerySyncState(ctx, snapshot); err != nil {
		return err
	}
	w.wake()
	return nil
}

func (w *Worker) wake() {
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

func (w *Worker) loop(ctx context.Context) {
	defer close(w.doneCh)

	var timer *time.Timer
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
	}
	defer stopTimer()

	for {
		w.mu.Lock()
		pending := w.state.Pending
		nextAt := cloneTime(w.state.NextAttemptAt)
		now := w.now()
		w.mu.Unlock()

		if pending {
			var wait time.Duration
			if nextAt != nil {
				wait = nextAt.Sub(now)
			}
			if wait <= 0 {
				w.runOnce(ctx)
				continue
			}
			stopTimer()
			timer = time.NewTimer(wait)
			select {
			case <-w.stopCh:
				return
			case <-ctx.Done():
				return
			case <-w.wakeCh:
				continue
			case <-timer.C:
				continue
			}
		}

		stopTimer()
		select {
		case <-w.stopCh:
			return
		case <-ctx.Done():
			return
		case <-w.wakeCh:
			continue
		}
	}
}

func (w *Worker) runOnce(ctx context.Context) {
	w.mu.Lock()
	w.syncInProgress = true
	paths := append([]string(nil), w.state.AffectedPaths...)
	reason := w.state.PendingReason
	reqAt := cloneTime(w.state.LastScanRequestedAt)
	w.mu.Unlock()

	err := w.executeSync(ctx, reason, paths)

	w.mu.Lock()
	w.syncInProgress = false
	now := w.now()

	if err != nil {
		w.state.ConsecutiveFailures++
		w.state.LastError = err.Error()
		backoff := w.computeBackoff(w.state.ConsecutiveFailures)
		next := now.Add(backoff)
		w.state.NextAttemptAt = &next
		w.state.Pending = true
		w.state.UpdatedAt = now
		w.logger.Warn("gallery sync failed; scheduled retry",
			slog.String("reason", reason),
			slog.Int("consecutive_failures", w.state.ConsecutiveFailures),
			slog.Duration("retry_in", backoff),
			slog.String("error", err.Error()),
		)
	} else {
		// If a newer request arrived while this sync was running, keep pending=true so it coalesces cleanly.
		newerRequested := w.state.LastScanRequestedAt != nil && reqAt != nil && w.state.LastScanRequestedAt.After(*reqAt)
		if !newerRequested {
			w.state.Pending = false
			w.pendingSince = time.Time{}
			w.state.PendingReason = ""
			w.state.AffectedPaths = nil
			w.state.NextAttemptAt = nil
		} else {
			wait := w.debounce
			if w.minScanCooldown > wait {
				wait = w.minScanCooldown
			}
			next := now.Add(wait)
			w.pendingSince = now
			w.state.NextAttemptAt = &next
		}
		w.state.LastScanCompletedAt = &now
		w.state.LastError = ""
		w.state.ConsecutiveFailures = 0
		w.state.UpdatedAt = now
		w.logger.Info("gallery sync completed",
			slog.String("reason", reason),
			slog.Int("affected_paths", len(paths)),
		)
	}
	snapshot := w.state
	w.mu.Unlock()

	// Persist with background context if request context is still alive, bounded timeout.
	saveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if saveErr := w.store.SaveGallerySyncState(saveCtx, snapshot); saveErr != nil {
		w.logger.Error("failed to persist gallery sync state", slog.String("error", saveErr.Error()))
	}
}

func (w *Worker) executeSync(ctx context.Context, reason string, paths []string) error {
	syncStart := w.now()
	w.logger.Info("gallery sync stage started",
		slog.String("stage", "start"),
		slog.String("reason", reason),
		slog.Int("affected_paths", len(paths)),
	)

	stageStart := w.now()
	if err := w.rclone.CheckAvailable(ctx); err != nil {
		w.logger.Warn("gallery sync stage failed",
			slog.String("stage", "rclone_health_check"),
			slog.String("reason", reason),
			slog.Duration("duration", w.now().Sub(stageStart)),
			slog.String("error", err.Error()),
		)
		return err
	}
	w.logger.Info("gallery sync stage passed",
		slog.String("stage", "rclone_health_check"),
		slog.String("reason", reason),
		slog.Duration("duration", w.now().Sub(stageStart)),
	)

	// Refresh only the affected directories (non-recursively) instead of wiping
	// the entire VFS directory cache with vfs/forget. Fall back to vfs/forget
	// only if vfs/refresh fails.
	stageStart = w.now()
	if err := w.rclone.Refresh(ctx, paths); err != nil {
		w.logger.Warn("gallery sync stage failed: vfs/refresh failed; falling back to vfs/forget",
			slog.String("stage", "rclone_vfs_refresh"),
			slog.String("reason", reason),
			slog.Int("affected_paths", len(paths)),
			slog.Duration("duration", w.now().Sub(stageStart)),
			slog.String("error", err.Error()),
		)
		forgetStart := w.now()
		if forgetErr := w.rclone.Forget(ctx, paths); forgetErr != nil {
			w.logger.Warn("gallery sync stage failed",
				slog.String("stage", "rclone_vfs_forget"),
				slog.String("reason", reason),
				slog.Duration("duration", w.now().Sub(forgetStart)),
				slog.String("error", forgetErr.Error()),
			)
			return err
		}
		w.logger.Info("gallery sync stage passed (fallback)",
			slog.String("stage", "rclone_vfs_forget"),
			slog.String("reason", reason),
			slog.Int("affected_paths", len(paths)),
			slog.Duration("duration", w.now().Sub(forgetStart)),
		)
	} else {
		w.logger.Info("gallery sync stage passed",
			slog.String("stage", "rclone_vfs_refresh"),
			slog.String("reason", reason),
			slog.Int("affected_paths", len(paths)),
			slog.Duration("duration", w.now().Sub(stageStart)),
		)
	}

	// Best-effort mount visibility confirmation (only active when RCLONE_MOUNT_PATH is set).
	// Do not permanently block Immich scans if an individual tracked path is missing/stale
	// (e.g. deleted in R2 or overwritten PendingReason from a subsequent manual/upload trigger).
	if len(paths) > 0 && reason != "manual" {
		stageStart = w.now()
		expectExists := reason != "delete"
		sampleLimit := len(paths)
		if sampleLimit > 20 {
			sampleLimit = 20
		}
		var confirmed, mismatched int
		for _, p := range paths[:sampleLimit] {
			if err := w.rclone.ConfirmPathState(ctx, p, expectExists); err != nil {
				if ctx.Err() != nil {
					w.logger.Warn("gallery sync stage aborted",
						slog.String("stage", "mount_confirm"),
						slog.String("reason", reason),
						slog.Bool("expect_exists", expectExists),
						slog.Duration("duration", w.now().Sub(stageStart)),
						slog.String("error", err.Error()),
					)
					return err
				}
				mismatched++
				w.logger.Warn("gallery sync stage warning: mount path state mismatch; proceeding with scan",
					slog.String("stage", "mount_confirm"),
					slog.String("reason", reason),
					slog.String("object_key", p),
					slog.Bool("expect_exists", expectExists),
					slog.String("error", err.Error()),
				)
				continue
			}
			confirmed++
		}
		w.logger.Info("gallery sync stage completed",
			slog.String("stage", "mount_confirm"),
			slog.String("reason", reason),
			slog.Int("checked_paths", sampleLimit),
			slog.Int("confirmed_paths", confirmed),
			slog.Int("mismatched_paths", mismatched),
			slog.Bool("expect_exists", expectExists),
			slog.Duration("duration", w.now().Sub(stageStart)),
		)
	}

	// Avoid overlapping Immich library scans when the API supports checking queue state.
	stageStart = w.now()
	running, supported, err := w.immich.IsLibraryScanRunning(ctx)
	if err != nil {
		w.logger.Debug("immich overlap check failed; proceeding with scan",
			slog.String("stage", "immich_overlap_check"),
			slog.Duration("duration", w.now().Sub(stageStart)),
			slog.String("error", err.Error()),
		)
	} else if supported && running {
		w.logger.Info("gallery sync stage deferred: immich scan already running",
			slog.String("stage", "immich_overlap_check"),
			slog.Duration("duration", w.now().Sub(stageStart)),
		)
		return errScanInProgress
	} else {
		w.logger.Info("gallery sync stage passed",
			slog.String("stage", "immich_overlap_check"),
			slog.Bool("supported", supported),
			slog.Bool("running", running),
			slog.Duration("duration", w.now().Sub(stageStart)),
		)
	}

	stageStart = w.now()
	if err := w.immich.ScanLibrary(ctx); err != nil {
		w.logger.Warn("gallery sync stage failed",
			slog.String("stage", "immich_scan"),
			slog.String("reason", reason),
			slog.Duration("duration", w.now().Sub(stageStart)),
			slog.String("error", err.Error()),
		)
		return err
	}
	w.logger.Info("gallery sync stage passed",
		slog.String("stage", "immich_scan"),
		slog.String("reason", reason),
		slog.Duration("stage_duration", w.now().Sub(stageStart)),
		slog.Duration("total_duration", w.now().Sub(syncStart)),
	)

	// Best-effort non-fatal mirroring of R2 custom folders into Immich albums.
	if reason != "delete" && reason != "manual" && len(paths) > 0 {
		w.scheduleAlbumSync(ctx, paths)
	}
	return nil
}

func (w *Worker) scheduleAlbumSync(ctx context.Context, paths []string) {
	syncer, ok := w.immich.(AlbumSyncer)
	if !ok {
		return
	}
	w.mu.Lock()
	prefix := w.r2Prefix
	delays := append([]time.Duration(nil), w.albumSyncDelays...)
	w.mu.Unlock()
	if len(delays) == 0 {
		delays = []time.Duration{0}
	}

	grouped := groupKeysByAlbum(prefix, paths)
	if len(grouped) == 0 {
		return
	}

	// Resolve or create every target album upfront before handing keys to the
	// background album-sync worker so albums exist before any asset-add work runs.
	albumNames := make([]string, 0, len(grouped))
	for albumName := range grouped {
		albumNames = append(albumNames, albumName)
	}
	sort.Strings(albumNames)
	for _, albumName := range albumNames {
		if _, err := w.resolveOrCreateAlbumID(ctx, syncer, albumName); err != nil {
			w.logger.Warn("immich album sync warning: upfront album create/resolve failed; will retry",
				slog.String("album", albumName),
				slog.String("error", err.Error()),
			)
		}
	}

	w.albumMu.Lock()
	if w.pendingAlbums == nil {
		w.pendingAlbums = make(map[string][]string, len(grouped))
	}
	for _, albumName := range albumNames {
		w.pendingAlbums[albumName] = mergeAlbumKeys(w.pendingAlbums[albumName], grouped[albumName])
	}
	w.albumDelays = delays
	w.albumRetryAttempt = 0
	w.albumScanStartedAt = w.now()
	w.albumWaitingOnScan = false
	w.albumGeneration++
	w.albumNextAttemptAt = w.now().Add(delays[0])
	startWorker := !w.albumRunning
	if startWorker {
		w.albumRunning = true
		w.albumWG.Add(1)
	}
	w.albumMu.Unlock()

	if startWorker {
		go w.runAlbumSyncLoop(ctx, syncer)
	} else if w.albumWakeCh != nil {
		select {
		case w.albumWakeCh <- struct{}{}:
		default:
		}
	}
}

func (w *Worker) runAlbumSyncLoop(ctx context.Context, syncer AlbumSyncer) {
	defer w.albumWG.Done()

	for {
		w.albumMu.Lock()
		if len(w.pendingAlbums) == 0 {
			w.albumRunning = false
			w.albumMu.Unlock()
			return
		}
		wait := w.albumNextAttemptAt.Sub(w.now())
		if wait > 0 {
			wakeCh := w.albumWakeCh
			w.albumMu.Unlock()
			timer := time.NewTimer(wait)
			select {
			case <-w.stopCh:
				timer.Stop()
				w.albumMu.Lock()
				w.albumRunning = false
				w.albumMu.Unlock()
				return
			case <-ctx.Done():
				timer.Stop()
				w.albumMu.Lock()
				w.albumRunning = false
				w.albumMu.Unlock()
				return
			case <-wakeCh:
				timer.Stop()
				continue
			case <-timer.C:
				continue
			}
		}

		attempt := w.albumRetryAttempt
		gen := w.albumGeneration
		albumNames := make([]string, 0, len(w.pendingAlbums))
		snapshot := make(map[string][]string, len(w.pendingAlbums))
		for albumName, keys := range w.pendingAlbums {
			albumNames = append(albumNames, albumName)
			snapshot[albumName] = append([]string(nil), keys...)
		}
		w.albumMu.Unlock()
		sort.Strings(albumNames)

		for _, albumName := range albumNames {
			select {
			case <-w.stopCh:
				w.albumMu.Lock()
				w.albumRunning = false
				w.albumMu.Unlock()
				return
			case <-ctx.Done():
				w.albumMu.Lock()
				w.albumRunning = false
				w.albumMu.Unlock()
				return
			default:
			}

			keys := snapshot[albumName]
			foundIDs := make([]string, 0, len(keys))
			seenIDs := make(map[string]struct{}, len(keys))
			foundKeys := make([]string, 0, len(keys))
			var stillMissing []string

			for _, key := range keys {
				assetID, err := syncer.FindAssetIDByObjectKey(ctx, key)
				if err != nil {
					w.logger.Warn("immich album sync warning: asset lookup failed",
						slog.String("album", albumName),
						slog.String("error", err.Error()),
					)
					stillMissing = append(stillMissing, key)
					continue
				}
				if assetID == "" {
					stillMissing = append(stillMissing, key)
					continue
				}
				foundKeys = append(foundKeys, key)
				if _, dup := seenIDs[assetID]; !dup {
					seenIDs[assetID] = struct{}{}
					foundIDs = append(foundIDs, assetID)
				}
			}

			if len(foundIDs) > 0 {
				albumID, err := w.resolveOrCreateAlbumID(ctx, syncer, albumName)
				if err != nil {
					w.logger.Warn("immich album sync warning: failed to resolve or create album",
						slog.String("album", albumName),
						slog.Int("attempt", attempt+1),
						slog.String("error", err.Error()),
					)
					continue
				}
				if err := syncer.AddAssetsToAlbum(ctx, albumID, foundIDs); err != nil {
					w.evictAlbumID(albumName, albumID)
					w.logger.Warn("immich album sync warning: failed to add assets to album",
						slog.String("album", albumName),
						slog.Int("asset_count", len(foundIDs)),
						slog.String("error", err.Error()),
					)
					continue
				}
				w.logger.Info("immich album synced from R2 folder",
					slog.String("album", albumName),
					slog.String("album_id", albumID),
					slog.Int("added_assets", len(foundIDs)),
					slog.Int("pending_assets", len(stillMissing)),
				)
			}

			// Remove only keys whose assets were successfully added to the album,
			// preserving any new keys queued concurrently for this same album.
			if len(foundKeys) > 0 {
				w.removeSyncedAlbumKeys(albumName, foundKeys)
			}
		}

		// If Immich is still actively running a library scan, do not exhaust the
		// post-scan retry budget while waiting for indexing to finish.
		scanRunning, scanSupported, scanErr := w.immich.IsLibraryScanRunning(ctx)
		activeScan := scanErr == nil && scanSupported && scanRunning

		w.albumMu.Lock()
		if len(w.pendingAlbums) == 0 {
			w.albumWaitingOnScan = false
			w.albumRunning = false
			w.albumMu.Unlock()
			return
		}
		// If a new batch arrived while we were running, immediately retry with its reset schedule.
		if w.albumGeneration != gen {
			w.albumMu.Unlock()
			continue
		}
		maxScanWait := w.albumScanMaxWait
		if maxScanWait <= 0 {
			maxScanWait = 30 * time.Minute
		}
		pollInterval := w.albumScanPollInterval
		if pollInterval <= 0 {
			pollInterval = 30 * time.Second
		}
		if activeScan && w.now().Sub(w.albumScanStartedAt) < maxScanWait {
			firstWait := !w.albumWaitingOnScan
			w.albumWaitingOnScan = true
			w.albumNextAttemptAt = w.now().Add(pollInterval)
			w.albumMu.Unlock()
			if firstWait {
				w.logger.Info("immich album sync waiting for active library scan",
					slog.Duration("poll_interval", pollInterval),
				)
			}
			continue
		}
		if w.albumWaitingOnScan && !activeScan {
			// Scan just finished; re-check immediately for newly imported assets.
			w.albumWaitingOnScan = false
			w.albumRetryAttempt = 0
			w.albumNextAttemptAt = w.now()
			w.albumMu.Unlock()
			continue
		}
		w.albumRetryAttempt++
		if w.albumRetryAttempt >= len(w.albumDelays) {
			remainingAlbums := len(w.pendingAlbums)
			remainingAssets := 0
			for _, keys := range w.pendingAlbums {
				remainingAssets += len(keys)
			}
			w.pendingAlbums = nil
			w.albumWaitingOnScan = false
			w.albumRunning = false
			w.albumMu.Unlock()
			w.logger.Warn("immich album sync finished with unindexed assets remaining",
				slog.Int("remaining_albums", remainingAlbums),
				slog.Int("remaining_assets", remainingAssets),
			)
			return
		}
		w.albumNextAttemptAt = w.now().Add(w.albumDelays[w.albumRetryAttempt])
		w.albumMu.Unlock()
	}
}

func (w *Worker) removeSyncedAlbumKeys(albumName string, syncedKeys []string) {
	done := make(map[string]struct{}, len(syncedKeys))
	for _, k := range syncedKeys {
		done[k] = struct{}{}
	}
	w.albumMu.Lock()
	defer w.albumMu.Unlock()
	existing := w.pendingAlbums[albumName]
	if len(existing) == 0 {
		delete(w.pendingAlbums, albumName)
		return
	}
	remaining := existing[:0]
	for _, k := range existing {
		if _, ok := done[k]; !ok {
			remaining = append(remaining, k)
		}
	}
	if len(remaining) == 0 {
		delete(w.pendingAlbums, albumName)
	} else {
		w.pendingAlbums[albumName] = remaining
	}
}

func mergeAlbumKeys(existing, added []string) []string {
	seen := make(map[string]struct{}, len(existing)+len(added))
	out := make([]string, 0, len(existing)+len(added))
	for _, k := range existing {
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	for _, k := range added {
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	return out
}

// resolveOrCreateAlbumID serializes album lookup and creation across concurrent
// album sync goroutines so overlapping upload batches never create duplicate
// Immich albums for the same R2 folder name.
func (w *Worker) resolveOrCreateAlbumID(ctx context.Context, syncer AlbumSyncer, albumName string) (string, error) {
	w.albumMu.Lock()
	defer w.albumMu.Unlock()

	if err := ctx.Err(); err != nil {
		return "", err
	}
	if id := w.albumIDs[albumName]; id != "" {
		return id, nil
	}

	// Refresh from Immich before creating so albums created by another batch,
	// a retried request, or directly in Immich are reused instead of duplicated.
	existing, err := syncer.ListAlbums(ctx)
	if err != nil {
		return "", fmt.Errorf("list albums: %w", err)
	}
	fresh := make(map[string]string, len(existing)+1)
	seenCached := make(map[string]bool)
	for _, a := range existing {
		if a.AlbumName == "" || a.ID == "" {
			continue
		}
		if w.albumIDs[a.AlbumName] == a.ID {
			fresh[a.AlbumName] = a.ID
			seenCached[a.AlbumName] = true
			continue
		}
		if !seenCached[a.AlbumName] {
			if _, already := fresh[a.AlbumName]; !already {
				fresh[a.AlbumName] = a.ID
			}
		}
	}
	w.albumIDs = fresh

	if id := w.albumIDs[albumName]; id != "" {
		return id, nil
	}

	created, err := syncer.CreateAlbum(ctx, albumName)
	if err != nil {
		return "", fmt.Errorf("create album: %w", err)
	}
	if created == nil || created.ID == "" {
		return "", fmt.Errorf("immich create album returned empty id for %q", albumName)
	}
	w.albumIDs[albumName] = created.ID
	return created.ID, nil
}

func (w *Worker) evictAlbumID(albumName, albumID string) {
	w.albumMu.Lock()
	defer w.albumMu.Unlock()
	if w.albumIDs[albumName] == albumID {
		delete(w.albumIDs, albumName)
	}
}

func groupKeysByAlbum(r2Prefix string, keys []string) map[string][]string {
	out := make(map[string][]string)
	for _, key := range keys {
		rel := strings.TrimLeft(key, "/")
		if r2Prefix != "" && strings.HasPrefix(rel, r2Prefix) {
			rel = strings.TrimPrefix(rel, r2Prefix)
		}
		dir := path.Dir(rel)
		if dir == "." || dir == "" || dir == "/" {
			continue
		}
		if defaultDateFolderRe.MatchString(dir) {
			continue
		}
		out[dir] = append(out[dir], key)
	}
	return out
}

var errScanInProgress = &retryableError{msg: "immich library scan already in progress"}

type retryableError struct {
	msg string
}

func (e *retryableError) Error() string { return e.msg }

func (w *Worker) computeBackoff(failures int) time.Duration {
	if failures <= 1 {
		return w.baseRetry
	}
	d := w.baseRetry
	for i := 1; i < failures; i++ {
		if d >= w.maxRetry/2 {
			return w.maxRetry
		}
		d *= 2
	}
	if d > w.maxRetry {
		return w.maxRetry
	}
	return d
}

func mergePaths(existing, added []string) []string {
	if len(added) == 0 {
		return existing
	}
	const maxTrackedPaths = 500
	seen := make(map[string]struct{}, len(existing)+len(added))
	out := make([]string, 0, len(existing)+len(added))
	for _, p := range existing {
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	for _, p := range added {
		if p == "" {
			continue
		}
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			out = append(out, p)
		}
		if len(out) >= maxTrackedPaths {
			break
		}
	}
	return out
}

func cloneTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}
