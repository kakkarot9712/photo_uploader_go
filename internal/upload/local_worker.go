package upload

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"photo-vault/internal/gallery"
	"photo-vault/internal/staging"
	"photo-vault/internal/storage"
	"photo-vault/internal/store"
)

// MountVerifier is optionally implemented by rclone controllers that can verify
// mergerfs mount health and actual file readability on disk.
type MountVerifier interface {
	CheckAvailable(ctx context.Context) error
	Refresh(ctx context.Context, objectKeys []string) error
	CheckMergerFSHealth(ctx context.Context) error
	ConfirmObjectReadable(ctx context.Context, mountRoot, objectKey string, expectedSize int64) (os.FileInfo, error)
	MountPath() string
	MergerFSPath() string
}

// AssetInspector is optionally implemented by Immich clients that support
// per-asset discovery and thumbnail/preview availability verification.
type AssetInspector interface {
	FindAssetByObjectKey(ctx context.Context, objectKey, externalLibPath string) (*gallery.AssetDetail, error)
	GetAsset(ctx context.Context, assetID string) (*gallery.AssetDetail, error)
	CheckThumbnailAvailable(ctx context.Context, assetID, size string) (available bool, supported bool, err error)
}

// PipelineConfig tunes the background local-first upload, Immich polling, and cleanup worker.
type PipelineConfig struct {
	ExternalLibraryPath string
	PollInterval        time.Duration
	ProcessingTimeout   time.Duration
	CleanupInterval     time.Duration
	CleanupGracePeriod  time.Duration
	Concurrency         int
	BaseRetry           time.Duration
	MaxRetry            time.Duration
	MaxR2Retries        int
	OrphanTempMaxAge    time.Duration
}

// LocalPipeline orchestrates crash-recoverable R2 upload, verification, targeted
// rclone cache refresh, Immich per-asset processing detection, and safe local cleanup.
type LocalPipeline struct {
	store            *store.Store
	objectStore      storage.Store
	stagingMgr       *staging.Manager
	mounts           MountVerifier
	immich           AssetInspector
	galleryScheduler GalleryScheduler
	invalidateUsage  func()
	logger           *slog.Logger
	cfg              PipelineConfig
	now              func() time.Time

	inFlightMu sync.Mutex
	inFlight   map[string]struct{}

	wakeCh   chan struct{}
	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}
	started  bool
	mu       sync.Mutex

	lastOrphanScan time.Time
	lastDeferLog   time.Time
}

var (
	preR2LifecycleStates = []string{
		store.LifecycleStagedLocally,
		store.LifecycleUploadingToR2,
		store.LifecycleUploadedToR2,
	}
	readyForScanLifecycleStates = []string{
		store.LifecycleR2Verified,
		store.LifecycleCacheRefreshed,
	}
	postScanLifecycleStates = []string{
		store.LifecycleImmichScanQueued,
		store.LifecycleImmichProcessing,
		store.LifecycleImmichProcessingCompleted,
		store.LifecycleLocalCleanupPending,
	}
	activeLifecycleStates = []string{
		store.LifecycleStagedLocally,
		store.LifecycleUploadingToR2,
		store.LifecycleUploadedToR2,
		store.LifecycleR2Verified,
		store.LifecycleCacheRefreshed,
		store.LifecycleImmichScanQueued,
		store.LifecycleImmichProcessing,
		store.LifecycleImmichProcessingCompleted,
		store.LifecycleLocalCleanupPending,
	}
)

// NewLocalPipeline constructs a new background LocalPipeline worker.
func NewLocalPipeline(
	st *store.Store,
	objStore storage.Store,
	stagingMgr *staging.Manager,
	mounts MountVerifier,
	immich AssetInspector,
	gal GalleryScheduler,
	invalidateUsage func(),
	logger *slog.Logger,
	cfg PipelineConfig,
) *LocalPipeline {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 10 * time.Second
	}
	if cfg.ProcessingTimeout <= 0 {
		cfg.ProcessingTimeout = 30 * time.Minute
	}
	if cfg.CleanupInterval <= 0 {
		cfg.CleanupInterval = time.Minute
	}
	if cfg.CleanupGracePeriod < 0 {
		cfg.CleanupGracePeriod = 2 * time.Minute
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 2
	}
	if cfg.BaseRetry <= 0 {
		cfg.BaseRetry = 5 * time.Second
	}
	if cfg.MaxRetry <= 0 {
		cfg.MaxRetry = 15 * time.Minute
	}
	if cfg.MaxR2Retries <= 0 {
		cfg.MaxR2Retries = 8
	}
	if cfg.OrphanTempMaxAge <= 0 {
		cfg.OrphanTempMaxAge = 15 * time.Minute
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &LocalPipeline{
		store:            st,
		objectStore:      objStore,
		stagingMgr:       stagingMgr,
		mounts:           mounts,
		immich:           immich,
		galleryScheduler: gal,
		invalidateUsage:  invalidateUsage,
		logger:           logger,
		cfg:              cfg,
		now:              func() time.Time { return time.Now().UTC() },
		inFlight:         make(map[string]struct{}),
		wakeCh:           make(chan struct{}, 1),
		stopCh:           make(chan struct{}),
		doneCh:           make(chan struct{}),
	}
}

// SetClock overrides the time source (used in tests).
func (p *LocalPipeline) SetClock(fn func() time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.now = fn
}

// Start launches the background recovery and lifecycle worker goroutine.
func (p *LocalPipeline) Start(ctx context.Context) {
	p.mu.Lock()
	if p.started {
		p.mu.Unlock()
		return
	}
	p.started = true
	p.mu.Unlock()
	go p.loop(ctx)
}

// Stop signals the worker to exit gracefully and waits for in-flight tasks.
func (p *LocalPipeline) Stop(ctx context.Context) {
	p.stopOnce.Do(func() {
		close(p.stopCh)
	})
	p.mu.Lock()
	started := p.started
	p.mu.Unlock()
	if !started {
		return
	}
	select {
	case <-p.doneCh:
	case <-ctx.Done():
	}
}

// Wake nudges the worker to scan immediately for newly staged items.
func (p *LocalPipeline) Wake() {
	select {
	case p.wakeCh <- struct{}{}:
	default:
	}
}

func (p *LocalPipeline) loop(ctx context.Context) {
	defer close(p.doneCh)
	p.logger.Info("local-first upload pipeline worker started",
		slog.Duration("poll_interval", p.cfg.PollInterval),
		slog.Duration("cleanup_interval", p.cfg.CleanupInterval),
		slog.Duration("cleanup_grace_period", p.cfg.CleanupGracePeriod),
		slog.Int("concurrency", p.cfg.Concurrency),
	)

	// Immediately attempt crash recovery on startup.
	p.RunOnce(ctx)

	ticker := time.NewTicker(p.cfg.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-p.stopCh:
			return
		case <-ctx.Done():
			return
		case <-p.wakeCh:
			p.RunOnce(ctx)
		case <-ticker.C:
			p.RunOnce(ctx)
		}
	}
}

// StagingFlushResult summarizes an explicit operator flush of verified local staging files.
type StagingFlushResult struct {
	RemovedFiles           int   `json:"removedFiles"`
	FreedBytes             int64 `json:"freedBytes"`
	TempFilesRemoved       int   `json:"tempFilesRemoved"`
	SkippedUnverifiedCount int   `json:"skippedUnverifiedCount"`
	FailedCount            int   `json:"failedCount"`
}

// FlushSafeStaging removes inactive temp files and deletes ONLY local staged copies
// whose R2 object passes live HeadObject + size/type/checksum verification.
// Unverified or in-flight files are strictly retained to prevent data loss.
// HeadObject verification runs with bounded concurrency and a graceful time budget
// so large staging queues return a clean summary instead of dropping the HTTP connection.
func (p *LocalPipeline) FlushSafeStaging(ctx context.Context) (StagingFlushResult, error) {
	var res StagingFlushResult
	if p.stagingMgr == nil {
		return res, errors.New("local staging is not enabled")
	}

	// Remove inactive stale temp files (activeTemps are always skipped by CleanupOrphanedTempFiles).
	if removed, err := p.stagingMgr.CleanupOrphanedTempFiles(time.Minute); err != nil {
		p.logger.Warn("orphan temp file cleanup failed during staging flush", slog.String("error", err.Error()))
	} else {
		res.TempFilesRemoved = removed
	}

	// Include items even if next_attempt_at is in the future (e.g. cleanup grace period or retained retry).
	now := p.now()
	items, err := p.store.ListItemsByLifecycleStates(ctx, activeLifecycleStates, now.Add(365*24*time.Hour), 1000)
	if err != nil {
		return res, fmt.Errorf("list staged items for flush: %w", err)
	}

	// Pre-filter unverified items immediately without wasting WAN HeadObject calls.
	candidates := make([]store.UploadItem, 0, len(items))
	for _, it := range items {
		if it.R2VerifiedAt == nil {
			res.SkippedUnverifiedCount++
			continue
		}
		candidates = append(candidates, it)
	}

	// Bound total flush duration so the endpoint always returns a JSON summary cleanly.
	const (
		flushMaxConcurrency = 8
		flushTimeBudget     = 90 * time.Second
	)
	flushCtx, cancel := context.WithTimeout(ctx, flushTimeBudget)
	defer cancel()

	var (
		resMu sync.Mutex
		wg    sync.WaitGroup
		sem   = make(chan struct{}, flushMaxConcurrency)
	)

	for _, item := range candidates {
		if flushCtx.Err() != nil {
			resMu.Lock()
			res.SkippedUnverifiedCount++
			resMu.Unlock()
			continue
		}
		if !p.tryClaim(item.ID) {
			resMu.Lock()
			res.SkippedUnverifiedCount++
			resMu.Unlock()
			continue
		}

		wg.Add(1)
		go func(it store.UploadItem) {
			defer wg.Done()
			defer p.release(it.ID)

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-flushCtx.Done():
				resMu.Lock()
				res.SkippedUnverifiedCount++
				resMu.Unlock()
				return
			}

			info, err := p.objectStore.HeadObject(flushCtx, it.ObjectKey)
			if err != nil {
				resMu.Lock()
				res.SkippedUnverifiedCount++
				resMu.Unlock()
				return
			}
			if vErr := p.verifyR2Metadata(it, info); vErr != nil {
				resMu.Lock()
				res.SkippedUnverifiedCount++
				resMu.Unlock()
				return
			}

			localFI, _, statErr := p.stagingMgr.VerifyStagedFile(p.objectStore.Prefix(), it.ObjectKey, it.DeclaredSize)
			if errors.Is(statErr, os.ErrNotExist) {
				// Already absent locally; reconcile DB state cleanly since R2 is verified.
				now := p.now()
				it.CleanedUpAt = &now
				it.LocalCleanupStatus = store.CleanupStatusCompleted
				it.LifecycleState = store.LifecycleCompleted
				it.LastErrorDetail = ""
				it.NextAttemptAt = nil
				it.UpdatedAt = now
				_ = p.store.UpdateUploadItemLifecycle(ctx, it)
				return
			}
			if statErr != nil {
				resMu.Lock()
				res.FailedCount++
				resMu.Unlock()
				return
			}

			if err := p.stagingMgr.RemoveStagedFile(p.objectStore.Prefix(), it.ObjectKey); err != nil {
				p.logger.Warn("failed to remove verified local staged file during flush",
					slog.String("upload_id", it.ID),
					slog.String("error", err.Error()),
				)
				resMu.Lock()
				res.FailedCount++
				resMu.Unlock()
				return
			}

			now := p.now()
			it.CleanedUpAt = &now
			it.LocalCleanupStatus = store.CleanupStatusCompleted
			it.LifecycleState = store.LifecycleCompleted
			it.LastErrorDetail = ""
			it.NextAttemptAt = nil
			it.UpdatedAt = now
			if err := p.store.UpdateUploadItemLifecycle(ctx, it); err != nil {
				resMu.Lock()
				res.FailedCount++
				resMu.Unlock()
				return
			}

			resMu.Lock()
			res.RemovedFiles++
			if localFI != nil {
				res.FreedBytes += localFI.Size()
			}
			resMu.Unlock()
		}(item)
	}
	wg.Wait()

	p.logger.Info("flushed verified local staging files",
		slog.Int("removed_files", res.RemovedFiles),
		slog.Int64("freed_bytes", res.FreedBytes),
		slog.Int("temp_files_removed", res.TempFilesRemoved),
		slog.Int("skipped_unverified", res.SkippedUnverifiedCount),
		slog.Int("failed_count", res.FailedCount),
	)
	return res, nil
}

// RunOnce processes one bounded batch of ready lifecycle items and performs
// periodic orphan temp file cleanup. Exposed for deterministic testing.
func (p *LocalPipeline) RunOnce(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	now := p.now()
	if p.stagingMgr != nil && (p.lastOrphanScan.IsZero() || now.Sub(p.lastOrphanScan) >= p.cfg.CleanupInterval) {
		p.lastOrphanScan = now
		if removed, err := p.stagingMgr.CleanupOrphanedTempFiles(p.cfg.OrphanTempMaxAge); err != nil {
			p.logger.Warn("orphan temp file cleanup error", slog.String("error", err.Error()))
		} else if removed > 0 {
			p.logger.Info("removed orphaned staging temp files", slog.Int("count", removed))
		}
	}

	// Phase 1 (highest priority): upload & verify staged files in R2 while keeping
	// their local staged copies intact on disk.
	preR2Items, err := p.store.ListItemsByLifecycleStates(ctx, preR2LifecycleStates, now, p.cfg.Concurrency*4)
	if err != nil {
		if ctx.Err() == nil {
			p.logger.Warn("failed to list pre-R2 local lifecycle items", slog.String("error", err.Error()))
		}
		return
	}
	ranPreR2 := len(preR2Items) > 0
	if ranPreR2 {
		p.runItemsConcurrently(ctx, preR2Items)
	}

	// Phase 2: Only refresh rclone cache and trigger Immich scan AFTER ALL local-mode
	// uploads have been uploaded and verified in R2 (with local copies still preserved).
	if !ranPreR2 && ctx.Err() == nil {
		nowCheck := p.now()
		hasPendingPreR2, pErr := p.store.HasPendingPreR2LocalUploads(ctx, nowCheck)
		if pErr != nil {
			p.logger.Warn("failed to check pending pre-R2 local uploads", slog.String("error", pErr.Error()))
		} else if hasPendingPreR2 {
			if ready, rErr := p.store.ListItemsByLifecycleStates(ctx, readyForScanLifecycleStates, nowCheck, 1); rErr == nil && len(ready) > 0 {
				if p.lastDeferLog.IsZero() || nowCheck.Sub(p.lastDeferLog) >= 30*time.Second {
					p.lastDeferLog = nowCheck
					p.logger.Info("deferring immich scan until remaining staged files are verified in R2")
				}
			}
		} else {
			p.lastDeferLog = time.Time{}
			p.runScanSubmissionPhase(ctx, nowCheck)
		}
	} else if ranPreR2 && ctx.Err() == nil {
		// Re-wake immediately ONLY when there is actually runnable work ready right now
		// (avoids spinning at 100% CPU while an item waits on retry backoff or RECEIVED).
		nowCheck := p.now()
		if readyPre, rErr := p.store.ListItemsByLifecycleStates(ctx, preR2LifecycleStates, nowCheck, 1); rErr == nil && len(readyPre) > 0 {
			p.Wake()
		} else if more, mErr := p.store.HasPendingPreR2LocalUploads(ctx, nowCheck); mErr == nil && !more {
			if readyScan, sErr := p.store.ListItemsByLifecycleStates(ctx, readyForScanLifecycleStates, nowCheck, 1); sErr == nil && len(readyScan) > 0 {
				p.Wake()
			}
		}
	}

	// Phase 3: Poll Immich per-asset processing and perform safe local cleanup for
	// previously scanned items (never removes local files before Immich finishes + grace period).
	if ctx.Err() == nil {
		postItems, err := p.store.ListItemsByLifecycleStates(ctx, postScanLifecycleStates, p.now(), p.cfg.Concurrency*4)
		if err != nil {
			if ctx.Err() == nil {
				p.logger.Warn("failed to list post-scan local lifecycle items", slog.String("error", err.Error()))
			}
			return
		}
		if len(postItems) > 0 {
			p.runItemsConcurrently(ctx, postItems)
		}
	}
}

func (p *LocalPipeline) runItemsConcurrently(ctx context.Context, items []store.UploadItem) {
	sem := make(chan struct{}, p.cfg.Concurrency)
	var wg sync.WaitGroup
	for _, item := range items {
		if !p.tryClaim(item.ID) {
			continue
		}
		wg.Add(1)
		go func(it store.UploadItem) {
			defer wg.Done()
			defer p.release(it.ID)
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			p.advanceItem(ctx, it)
		}(item)
	}
	wg.Wait()
}

func (p *LocalPipeline) runScanSubmissionPhase(ctx context.Context, now time.Time) {
	// Fetch ALL R2-verified / cache-refreshed items together so a single batched
	// cache refresh and coalesced Immich scan cover the entire completed upload.
	items, err := p.store.ListItemsByLifecycleStates(ctx, readyForScanLifecycleStates, now, 5000)
	if err != nil {
		if ctx.Err() == nil {
			p.logger.Warn("failed to list R2-verified items for scan", slog.String("error", err.Error()))
		}
		return
	}
	if len(items) == 0 {
		return
	}

	var claimed []store.UploadItem
	for _, it := range items {
		if p.tryClaim(it.ID) {
			claimed = append(claimed, it)
		}
	}
	if len(claimed) == 0 {
		return
	}
	defer func() {
		for _, it := range claimed {
			p.release(it.ID)
		}
	}()

	var (
		needRefresh []store.UploadItem
		refreshKeys []string
		scanItems   []store.UploadItem
	)
	for _, it := range claimed {
		if it.LifecycleState == store.LifecycleCacheRefreshed {
			scanItems = append(scanItems, it)
		} else {
			needRefresh = append(needRefresh, it)
			refreshKeys = append(refreshKeys, it.ObjectKey)
		}
	}

	if len(needRefresh) > 0 {
		stageStart := p.now()
		if p.mounts != nil {
			if err := p.mounts.CheckAvailable(ctx); err != nil {
				p.logger.Warn("rclone/mount health check failed before batched cache refresh",
					slog.Int("item_count", len(needRefresh)),
					slog.Duration("duration", p.now().Sub(stageStart)),
					slog.String("error", err.Error()),
				)
				for _, it := range needRefresh {
					p.scheduleRetry(ctx, it, "mount health check failed: "+err.Error(), false)
				}
				return
			}
			if err := p.mounts.Refresh(ctx, refreshKeys); err != nil {
				p.logger.Warn("rclone batched vfs/refresh failed",
					slog.Int("item_count", len(needRefresh)),
					slog.Duration("duration", p.now().Sub(stageStart)),
					slog.String("error", err.Error()),
				)
				for _, it := range needRefresh {
					p.scheduleRetry(ctx, it, "rclone vfs/refresh failed: "+err.Error(), false)
				}
				return
			}
			if err := p.mounts.CheckMergerFSHealth(ctx); err != nil {
				p.logger.Warn("mergerfs mount unhealthy; refusing to trigger immich scan",
					slog.Int("item_count", len(needRefresh)),
					slog.String("error", err.Error()),
				)
				for _, it := range needRefresh {
					p.scheduleRetry(ctx, it, "mergerfs mount unhealthy: "+err.Error(), false)
				}
				return
			}
		}

		rcloneMount := ""
		if p.mounts != nil {
			rcloneMount = p.mounts.MountPath()
		}
		refreshedNow := p.now()
		var notReadable int
		for _, it := range needRefresh {
			if rcloneMount != "" {
				if _, err := p.mounts.ConfirmObjectReadable(ctx, rcloneMount, it.ObjectKey, it.DeclaredSize); err != nil {
					notReadable++
					p.logger.Warn("object not yet readable via rclone mount",
						slog.String("upload_id", it.ID),
						slog.String("error", err.Error()),
					)
					p.scheduleRetry(ctx, it, "object not readable through rclone mount: "+err.Error(), false)
					continue
				}
			}
			it.LifecycleState = store.LifecycleCacheRefreshed
			it.CacheRefreshedAt = &refreshedNow
			it.RetryCount = 0
			it.LastErrorDetail = ""
			it.NextAttemptAt = &refreshedNow
			it.UpdatedAt = refreshedNow
			if err := p.store.UpdateUploadItemLifecycle(ctx, it); err != nil {
				continue
			}
			scanItems = append(scanItems, it)
		}
		if notReadable > 0 {
			p.logger.Info("deferring immich scan until all R2-verified files are readable on rclone mount",
				slog.Int("unreadable_count", notReadable),
				slog.Int("ready_count", len(scanItems)),
			)
			return
		}
		p.logger.Info("rclone directory cache refreshed and mounts verified for batch",
			slog.Int("item_count", len(scanItems)),
			slog.Duration("duration", p.now().Sub(stageStart)),
		)
	}

	if len(scanItems) == 0 || p.galleryScheduler == nil || ctx.Err() != nil {
		return
	}

	scanKeys := make([]string, 0, len(scanItems))
	for _, it := range scanItems {
		scanKeys = append(scanKeys, it.ObjectKey)
	}

	stageStart := p.now()
	if err := p.galleryScheduler.RequestSync(ctx, "upload", scanKeys); err != nil {
		p.logger.Warn("immich scan submission failed; will retry",
			slog.Int("item_count", len(scanKeys)),
			slog.Duration("duration", p.now().Sub(stageStart)),
			slog.String("error", err.Error()),
		)
		for _, it := range scanItems {
			if latest, gErr := p.store.GetUploadItem(ctx, it.ID); gErr == nil {
				p.scheduleRetry(ctx, *latest, "immich scan submission failed: "+err.Error(), false)
			}
		}
		return
	}

	queuedNow := p.now()
	p.logger.Info("immich scan queued for local-first batch",
		slog.Int("item_count", len(scanKeys)),
		slog.Duration("duration", queuedNow.Sub(stageStart)),
	)
	for _, it := range scanItems {
		latest, gErr := p.store.GetUploadItem(ctx, it.ID)
		if gErr != nil {
			continue
		}
		latest.LifecycleState = store.LifecycleImmichScanQueued
		latest.ScanQueuedAt = &queuedNow
		latest.ThumbnailStatus = store.ThumbnailStatusPending
		latest.RetryCount = 0
		latest.LastErrorDetail = ""
		nextPoll := queuedNow.Add(p.cfg.PollInterval)
		latest.NextAttemptAt = &nextPoll
		latest.UpdatedAt = queuedNow
		_ = p.store.UpdateUploadItemLifecycle(ctx, *latest)
	}
}

// advanceItem advances a single upload item through its persistent lifecycle state machine.
// Returns true if the item finished CACHE_REFRESHED and should be included in the batched scan call.
func (p *LocalPipeline) advanceItem(ctx context.Context, item store.UploadItem) bool {
	if p.stagingMgr == nil {
		return false
	}

	switch item.LifecycleState {
	case store.LifecycleStagedLocally:
		p.stepUploadToR2(ctx, item)
	case store.LifecycleUploadingToR2:
		p.stepRecoverUploadingToR2(ctx, item)
	case store.LifecycleUploadedToR2:
		p.stepVerifyR2(ctx, item)
	case store.LifecycleR2Verified:
		return p.stepRefreshCache(ctx, item)
	case store.LifecycleCacheRefreshed:
		return true
	case store.LifecycleImmichScanQueued:
		p.stepBeginImmichPolling(ctx, item)
	case store.LifecycleImmichProcessing:
		p.stepPollImmichProcessing(ctx, item)
	case store.LifecycleImmichProcessingCompleted:
		p.stepEnterCleanupPending(ctx, item)
	case store.LifecycleLocalCleanupPending:
		p.stepSafeCleanup(ctx, item)
	}
	return false
}

func (p *LocalPipeline) stepUploadToR2(ctx context.Context, item store.UploadItem) {
	uploader, ok := p.objectStore.(storage.ObjectUploader)
	if !ok {
		p.scheduleRetry(ctx, item, "object store does not support direct file upload", false)
		return
	}

	_, stagedPath, err := p.stagingMgr.VerifyStagedFile(p.objectStore.Prefix(), item.ObjectKey, item.DeclaredSize)
	if err != nil {
		p.scheduleRetry(ctx, item, "staged file verification failed before R2 upload: "+err.Error(), false)
		return
	}

	now := p.now()
	item.LifecycleState = store.LifecycleUploadingToR2
	item.LocalStagingPath = stagedPath
	item.UpdatedAt = now
	if err := p.store.UpdateUploadItemLifecycle(ctx, item); err != nil {
		return
	}

	start := p.now()
	res, err := uploader.PutFile(ctx, item.ObjectKey, stagedPath, item.ContentType, item.DeclaredSize, item.ChecksumSHA256)
	dur := p.now().Sub(start)
	if err != nil {
		p.logger.Warn("r2 upload from staging failed",
			slog.String("upload_id", item.ID),
			slog.Duration("duration", dur),
			slog.Int("retry_count", item.RetryCount),
			slog.String("error", err.Error()),
		)
		// Revert to STAGED_LOCALLY or stay UPLOADING_TO_R2 for clean retry; never delete staged file.
		exceeded := item.RetryCount+1 >= p.cfg.MaxR2Retries
		p.scheduleRetry(ctx, item, "R2 upload failed: "+err.Error(), exceeded)
		return
	}

	now = p.now()
	actual := item.DeclaredSize
	if res != nil && res.Size > 0 {
		actual = res.Size
	}
	item.ActualSize = &actual
	if res != nil && res.ETag != "" {
		item.ETag = res.ETag
	}
	item.R2UploadedAt = &now
	item.LifecycleState = store.LifecycleUploadedToR2
	item.LastErrorDetail = ""
	item.NextAttemptAt = &now
	item.UpdatedAt = now
	_ = p.store.UpdateUploadItemLifecycle(ctx, item)

	p.logger.Info("r2 upload from staging succeeded",
		slog.String("upload_id", item.ID),
		slog.Int64("size_bytes", actual),
		slog.Duration("duration", dur),
	)

	// Immediately proceed to verification in the same turn.
	p.stepVerifyR2(ctx, item)
}

func (p *LocalPipeline) stepRecoverUploadingToR2(ctx context.Context, item store.UploadItem) {
	// Before re-uploading after a crash/restart, check whether R2 already has the object.
	info, err := p.objectStore.HeadObject(ctx, item.ObjectKey)
	if err == nil && p.verifyR2Metadata(item, info) == nil {
		p.markR2Verified(ctx, item, info, 0)
		return
	}
	// Otherwise safely re-upload from the intact local staged copy.
	p.stepUploadToR2(ctx, item)
}

func (p *LocalPipeline) stepVerifyR2(ctx context.Context, item store.UploadItem) {
	start := p.now()
	info, err := p.objectStore.HeadObject(ctx, item.ObjectKey)
	dur := p.now().Sub(start)
	if err != nil {
		p.logger.Warn("r2 verification HeadObject failed",
			slog.String("upload_id", item.ID),
			slog.Duration("duration", dur),
			slog.String("error", err.Error()),
		)
		// Never delete staged copy on verification failure!
		if errors.Is(err, storage.ErrNotFound) {
			item.LifecycleState = store.LifecycleStagedLocally
		}
		p.scheduleRetry(ctx, item, "R2 verification failed: "+err.Error(), false)
		return
	}

	if vErr := p.verifyR2Metadata(item, info); vErr != nil {
		p.logger.Warn("r2 verification metadata mismatch; retaining staged file",
			slog.String("upload_id", item.ID),
			slog.Duration("duration", dur),
			slog.String("error", vErr.Error()),
		)
		// Never delete local file when verification fails.
		exceeded := item.RetryCount+1 >= p.cfg.MaxR2Retries
		p.scheduleRetry(ctx, item, "R2 verification mismatch: "+vErr.Error(), exceeded)
		return
	}

	p.markR2Verified(ctx, item, info, dur)
}

func (p *LocalPipeline) verifyR2Metadata(item store.UploadItem, info *storage.ObjectInfo) error {
	if info == nil {
		return errors.New("empty object metadata")
	}
	if info.Size != item.DeclaredSize {
		return fmt.Errorf("size mismatch: R2=%d local=%d", info.Size, item.DeclaredSize)
	}
	if info.ContentType != "" && normalizeMIME(info.ContentType) != normalizeMIME(item.ContentType) {
		return fmt.Errorf("content-type mismatch: R2=%q local=%q", info.ContentType, item.ContentType)
	}
	if item.ChecksumSHA256 != "" {
		if metaSHA := strings.TrimSpace(info.Metadata["sha256"]); metaSHA != "" {
			if !strings.EqualFold(metaSHA, item.ChecksumSHA256) {
				return fmt.Errorf("sha256 metadata mismatch")
			}
		}
		if info.ChecksumSHA256 != "" {
			raw, err := hex.DecodeString(item.ChecksumSHA256)
			if err == nil {
				expectedB64 := base64.StdEncoding.EncodeToString(raw)
				if info.ChecksumSHA256 != expectedB64 {
					return fmt.Errorf("r2 native sha256 checksum mismatch")
				}
			}
		}
	}
	// Never assume a multipart S3 ETag (contains '-') is an MD5 checksum.
	// Only compare ETag when it is a plain 32-hex single-part MD5 digest.
	if item.ChecksumMD5 != "" && isSinglePartMD5ETag(info.ETag) {
		if !strings.EqualFold(info.ETag, item.ChecksumMD5) {
			return fmt.Errorf("single-part ETag MD5 mismatch")
		}
	}
	return nil
}

func (p *LocalPipeline) markR2Verified(ctx context.Context, item store.UploadItem, info *storage.ObjectInfo, dur time.Duration) {
	now := p.now()
	actual := info.Size
	item.ActualSize = &actual
	item.ETag = info.ETag
	// Per AGENTS.md rule 8: once R2 upload is verified, item status is completed even if rclone/Immich are unavailable.
	item.Status = store.ItemStatusCompleted
	item.ErrorMsg = ""
	item.LastErrorDetail = ""
	item.RetryCount = 0
	item.R2VerifiedAt = &now
	item.LifecycleState = store.LifecycleR2Verified
	item.LocalCleanupStatus = store.CleanupStatusStaged
	item.NextAttemptAt = &now
	item.UpdatedAt = now

	if err := p.store.UpdateUploadItemLifecycle(ctx, item); err != nil {
		p.logger.Error("failed to persist R2_VERIFIED state", slog.String("upload_id", item.ID), slog.String("error", err.Error()))
		return
	}
	if p.invalidateUsage != nil {
		p.invalidateUsage()
	}
	p.reconcileBatchStatus(ctx, item.BatchID, now)

	p.logger.Info("r2 upload verified",
		slog.String("upload_id", item.ID),
		slog.Int64("size_bytes", actual),
		slog.Duration("duration", dur),
	)
}

func (p *LocalPipeline) stepRefreshCache(ctx context.Context, item store.UploadItem) bool {
	if p.mounts == nil {
		now := p.now()
		item.LifecycleState = store.LifecycleCacheRefreshed
		item.CacheRefreshedAt = &now
		item.NextAttemptAt = &now
		item.UpdatedAt = now
		_ = p.store.UpdateUploadItemLifecycle(ctx, item)
		return true
	}

	start := p.now()
	if err := p.mounts.CheckAvailable(ctx); err != nil {
		p.logger.Warn("rclone/mount health check failed before cache refresh",
			slog.String("upload_id", item.ID),
			slog.Duration("duration", p.now().Sub(start)),
			slog.String("error", err.Error()),
		)
		p.scheduleRetry(ctx, item, "mount health check failed: "+err.Error(), false)
		return false
	}

	if err := p.mounts.Refresh(ctx, []string{item.ObjectKey}); err != nil {
		p.logger.Warn("rclone targeted vfs/refresh failed",
			slog.String("upload_id", item.ID),
			slog.Duration("duration", p.now().Sub(start)),
			slog.String("error", err.Error()),
		)
		p.scheduleRetry(ctx, item, "rclone vfs/refresh failed: "+err.Error(), false)
		return false
	}

	if rcloneMount := p.mounts.MountPath(); rcloneMount != "" {
		if _, err := p.mounts.ConfirmObjectReadable(ctx, rcloneMount, item.ObjectKey, item.DeclaredSize); err != nil {
			p.logger.Warn("object not yet readable via rclone mount",
				slog.String("upload_id", item.ID),
				slog.String("error", err.Error()),
			)
			p.scheduleRetry(ctx, item, "object not readable through rclone mount: "+err.Error(), false)
			return false
		}
	}

	if err := p.mounts.CheckMergerFSHealth(ctx); err != nil {
		p.logger.Warn("mergerfs mount unhealthy; refusing to trigger immich scan",
			slog.String("upload_id", item.ID),
			slog.String("error", err.Error()),
		)
		p.scheduleRetry(ctx, item, "mergerfs mount unhealthy: "+err.Error(), false)
		return false
	}

	now := p.now()
	item.LifecycleState = store.LifecycleCacheRefreshed
	item.CacheRefreshedAt = &now
	item.RetryCount = 0
	item.LastErrorDetail = ""
	item.NextAttemptAt = &now
	item.UpdatedAt = now
	if err := p.store.UpdateUploadItemLifecycle(ctx, item); err != nil {
		return false
	}

	p.logger.Info("rclone directory cache refreshed and mounts verified",
		slog.String("upload_id", item.ID),
		slog.Duration("duration", now.Sub(start)),
	)
	return true
}

func (p *LocalPipeline) stepBeginImmichPolling(ctx context.Context, item store.UploadItem) {
	now := p.now()
	item.LifecycleState = store.LifecycleImmichProcessing
	item.ThumbnailStatus = store.ThumbnailStatusPending
	item.UpdatedAt = now
	_ = p.store.UpdateUploadItemLifecycle(ctx, item)
	p.stepPollImmichProcessing(ctx, item)
}

func (p *LocalPipeline) stepPollImmichProcessing(ctx context.Context, item store.UploadItem) {
	if p.immich == nil {
		p.retainUnverified(ctx, item, "Immich per-asset inspection unavailable; retaining staged file")
		return
	}

	now := p.now()
	var detail *gallery.AssetDetail
	var err error
	if item.ImmichAssetID != "" {
		detail, err = p.immich.GetAsset(ctx, item.ImmichAssetID)
	} else {
		detail, err = p.immich.FindAssetByObjectKey(ctx, item.ObjectKey, p.cfg.ExternalLibraryPath)
	}
	if err != nil {
		p.scheduleRetry(ctx, item, "Immich asset lookup failed: "+err.Error(), false)
		return
	}
	if detail == nil || detail.ID == "" {
		if p.hasProcessingTimedOut(item, now) {
			p.retainUnverified(ctx, item, "Immich asset discovery timed out; retaining staged file safely")
			return
		}
		p.schedulePoll(ctx, item, "waiting for Immich to discover asset")
		return
	}

	if item.ImmichAssetID == "" {
		item.ImmichAssetID = detail.ID
		item.ImmichDiscoveredAt = &now
		var discDur time.Duration
		if item.ScanQueuedAt != nil {
			discDur = now.Sub(*item.ScanQueuedAt)
		}
		p.logger.Info("immich asset discovered",
			slog.String("upload_id", item.ID),
			slog.String("immich_asset_id", detail.ID),
			slog.Duration("discovery_duration", discDur),
		)
	}

	if detail.IsOffline || detail.IsTrashed {
		item.ThumbnailStatus = store.ThumbnailStatusFailed
		item.LocalCleanupStatus = store.CleanupStatusRetained
		p.scheduleRetry(ctx, item, fmt.Sprintf("Immich asset offline=%t trashed=%t; retaining staged file", detail.IsOffline, detail.IsTrashed), false)
		return
	}

	if !detail.HasMetadata || detail.Thumbhash == "" {
		if p.hasProcessingTimedOut(item, now) {
			p.retainUnverified(ctx, item, "Immich metadata/thumbhash generation timed out; retaining staged file")
			return
		}
		p.schedulePoll(ctx, item, fmt.Sprintf("waiting for Immich metadata=%t thumbhash=%t", detail.HasMetadata, detail.Thumbhash != ""))
		return
	}

	thumbOK, thumbSupported, err := p.immich.CheckThumbnailAvailable(ctx, detail.ID, "thumbnail")
	if err != nil {
		p.scheduleRetry(ctx, item, "Immich thumbnail check failed: "+err.Error(), false)
		return
	}
	if !thumbSupported {
		p.retainUnverified(ctx, item, "Immich thumbnail API check unsupported; retaining staged file")
		return
	}
	if !thumbOK {
		if p.hasProcessingTimedOut(item, now) {
			p.retainUnverified(ctx, item, "Immich thumbnail generation timed out; retaining staged file")
			return
		}
		p.schedulePoll(ctx, item, "waiting for Immich thumbnail generation")
		return
	}

	previewOK, previewSupported, err := p.immich.CheckThumbnailAvailable(ctx, detail.ID, "preview")
	if err != nil {
		p.scheduleRetry(ctx, item, "Immich preview check failed: "+err.Error(), false)
		return
	}
	if !previewSupported {
		p.retainUnverified(ctx, item, "Immich preview API check unsupported; retaining staged file")
		return
	}
	if !previewOK {
		if p.hasProcessingTimedOut(item, now) {
			p.retainUnverified(ctx, item, "Immich preview generation timed out; retaining staged file")
			return
		}
		p.schedulePoll(ctx, item, "waiting for Immich preview generation")
		return
	}

	item.ThumbnailStatus = store.ThumbnailStatusReady
	item.ImmichProcessedAt = &now
	item.LastErrorDetail = ""
	item.RetryCount = 0
	item.LifecycleState = store.LifecycleImmichProcessingCompleted
	item.UpdatedAt = now
	var procDur time.Duration
	if item.ImmichDiscoveredAt != nil {
		procDur = now.Sub(*item.ImmichDiscoveredAt)
	}
	p.logger.Info("immich processing completed",
		slog.String("upload_id", item.ID),
		slog.String("immich_asset_id", item.ImmichAssetID),
		slog.Duration("thumbnail_processing_duration", procDur),
	)
	_ = p.store.UpdateUploadItemLifecycle(ctx, item)
	p.stepEnterCleanupPending(ctx, item)
}

func (p *LocalPipeline) stepEnterCleanupPending(ctx context.Context, item store.UploadItem) {
	now := p.now()
	eligible := now.Add(p.cfg.CleanupGracePeriod)
	item.LifecycleState = store.LifecycleLocalCleanupPending
	item.LocalCleanupStatus = store.CleanupStatusPending
	item.CleanupEligibleAt = &eligible
	item.NextAttemptAt = &eligible
	item.UpdatedAt = now
	_ = p.store.UpdateUploadItemLifecycle(ctx, item)
}

func (p *LocalPipeline) stepSafeCleanup(ctx context.Context, item store.UploadItem) {
	now := p.now()
	if item.CleanupEligibleAt != nil && now.Before(*item.CleanupEligibleAt) {
		return
	}

	start := now
	retain := func(reason string) {
		item.LocalCleanupStatus = store.CleanupStatusRetained
		p.logger.Warn("local staging cleanup deferred; retaining file",
			slog.String("upload_id", item.ID),
			slog.String("reason", reason),
		)
		p.scheduleRetry(ctx, item, reason, false)
	}

	// Gate 1: R2 upload must be verified.
	if item.R2VerifiedAt == nil {
		retain("R2 verification timestamp missing")
		return
	}
	info, err := p.objectStore.HeadObject(ctx, item.ObjectKey)
	if err != nil {
		retain("R2 object verification failed before cleanup: " + err.Error())
		return
	}
	if vErr := p.verifyR2Metadata(item, info); vErr != nil {
		retain("R2 metadata check failed before cleanup: " + vErr.Error())
		return
	}

	// Gate 2: Local staged file exists and matches expected size.
	localFI, _, err := p.stagingMgr.VerifyStagedFile(p.objectStore.Prefix(), item.ObjectKey, item.DeclaredSize)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		retain("local staged file check failed: " + err.Error())
		return
	}

	// Gate 3: Remote object is readable via the underlying rclone mount.
	if p.mounts != nil && p.mounts.MountPath() != "" {
		remoteFI, err := p.mounts.ConfirmObjectReadable(ctx, p.mounts.MountPath(), item.ObjectKey, item.DeclaredSize)
		if err != nil {
			retain("remote object unreadable through rclone mount: " + err.Error())
			return
		}
		if localFI != nil {
			if localFI.Size() != remoteFI.Size() {
				retain(fmt.Sprintf("local/remote size mismatch: local=%d remote=%d", localFI.Size(), remoteFI.Size()))
				return
			}
			delta := localFI.ModTime().Sub(remoteFI.ModTime())
			if delta < 0 {
				delta = -delta
			}
			if delta > 5*time.Minute {
				p.logger.Info("local/remote mtime difference detected before staging cleanup",
					slog.String("upload_id", item.ID),
					slog.Duration("mtime_delta", delta),
				)
			}
		}
	}

	// Gate 4: Immich asset discovered and generated media still verified.
	if item.ImmichAssetID == "" || p.immich == nil {
		retain("Immich asset discovery not verified")
		return
	}
	detail, err := p.immich.GetAsset(ctx, item.ImmichAssetID)
	if err != nil || detail == nil || detail.IsOffline || detail.IsTrashed || !detail.HasMetadata || detail.Thumbhash == "" {
		retain("Immich asset not confirmed ready during cleanup check")
		return
	}
	thumbOK, thumbSup, err := p.immich.CheckThumbnailAvailable(ctx, item.ImmichAssetID, "thumbnail")
	if err != nil || !thumbSup || !thumbOK {
		retain("Immich thumbnail not confirmed available during cleanup check")
		return
	}
	prevOK, prevSup, err := p.immich.CheckThumbnailAvailable(ctx, item.ImmichAssetID, "preview")
	if err != nil || !prevSup || !prevOK {
		retain("Immich preview not confirmed available during cleanup check")
		return
	}

	// Gate 5: Delete ONLY the local staging file (never mergerfs, never R2).
	if err := p.stagingMgr.RemoveStagedFile(p.objectStore.Prefix(), item.ObjectKey); err != nil {
		retain("failed to remove local staging file: " + err.Error())
		return
	}

	// Post-cleanup check: confirm the exact same path remains readable through mergerfs (now R2 branch).
	if p.mounts != nil && p.mounts.MergerFSPath() != "" {
		postFI, err := p.mounts.ConfirmObjectReadable(ctx, p.mounts.MergerFSPath(), item.ObjectKey, item.DeclaredSize)
		if err != nil {
			p.logger.Error("post-cleanup mergerfs read verification failed",
				slog.String("upload_id", item.ID),
				slog.String("error", err.Error()),
			)
		} else if item.ModTimeUnix != nil {
			prevMod := time.Unix(*item.ModTimeUnix, 0).UTC()
			delta := postFI.ModTime().UTC().Sub(prevMod)
			if delta < 0 {
				delta = -delta
			}
			if delta > 5*time.Minute {
				p.logger.Info("mergerfs branch switch mtime delta observed",
					slog.String("upload_id", item.ID),
					slog.Duration("mtime_delta", delta),
				)
			}
		}
	}

	now = p.now()
	item.CleanedUpAt = &now
	item.LocalCleanupStatus = store.CleanupStatusCompleted
	item.LifecycleState = store.LifecycleCompleted
	item.LastErrorDetail = ""
	item.NextAttemptAt = nil
	item.UpdatedAt = now
	if err := p.store.UpdateUploadItemLifecycle(ctx, item); err != nil {
		p.logger.Error("failed to persist COMPLETED lifecycle state", slog.String("upload_id", item.ID), slog.String("error", err.Error()))
		return
	}

	var totalDur time.Duration
	if item.StagedAt != nil {
		totalDur = now.Sub(*item.StagedAt)
	}
	p.logger.Info("local staging cleanup completed",
		slog.String("upload_id", item.ID),
		slog.Duration("cleanup_duration", now.Sub(start)),
		slog.Duration("total_lifecycle_duration", totalDur),
	)
}

func (p *LocalPipeline) retainUnverified(ctx context.Context, item store.UploadItem, reason string) {
	now := p.now()
	item.ThumbnailStatus = store.ThumbnailStatusUnverified
	item.LocalCleanupStatus = store.CleanupStatusRetained
	item.LastErrorDetail = reason
	next := now.Add(p.computeRetryDelay(item.RetryCount + 1))
	item.RetryCount++
	item.NextAttemptAt = &next
	item.UpdatedAt = now
	_ = p.store.UpdateUploadItemLifecycle(ctx, item)
	p.logger.Warn("retaining staged file because Immich processing could not be verified",
		slog.String("upload_id", item.ID),
		slog.String("reason", reason),
	)
}

func (p *LocalPipeline) schedulePoll(ctx context.Context, item store.UploadItem, detail string) {
	now := p.now()
	next := now.Add(p.cfg.PollInterval)
	item.LastErrorDetail = detail
	item.NextAttemptAt = &next
	item.UpdatedAt = now
	_ = p.store.UpdateUploadItemLifecycle(ctx, item)
}

func (p *LocalPipeline) scheduleRetry(ctx context.Context, item store.UploadItem, detail string, terminal bool) {
	now := p.now()
	item.RetryCount++
	item.LastErrorDetail = detail
	if terminal {
		item.LifecycleState = store.LifecycleFailed
		item.Status = store.ItemStatusFailed
		item.ErrorMsg = detail
		item.NextAttemptAt = nil
	} else {
		next := now.Add(p.computeRetryDelay(item.RetryCount))
		item.NextAttemptAt = &next
	}
	item.UpdatedAt = now
	_ = p.store.UpdateUploadItemLifecycle(ctx, item)
	if terminal {
		p.reconcileBatchStatus(ctx, item.BatchID, now)
	}
}

func (p *LocalPipeline) hasProcessingTimedOut(item store.UploadItem, now time.Time) bool {
	if item.ScanQueuedAt != nil {
		return now.Sub(*item.ScanQueuedAt) >= p.cfg.ProcessingTimeout
	}
	if item.StagedAt != nil {
		return now.Sub(*item.StagedAt) >= p.cfg.ProcessingTimeout
	}
	return false
}

func (p *LocalPipeline) computeRetryDelay(failures int) time.Duration {
	if failures <= 1 {
		return p.cfg.BaseRetry
	}
	d := p.cfg.BaseRetry
	for i := 1; i < failures; i++ {
		if d >= p.cfg.MaxRetry/2 {
			return p.cfg.MaxRetry
		}
		d *= 2
	}
	if d > p.cfg.MaxRetry {
		return p.cfg.MaxRetry
	}
	return d
}

func (p *LocalPipeline) reconcileBatchStatus(ctx context.Context, batchID string, now time.Time) {
	batch, err := p.store.GetUploadBatch(ctx, batchID)
	if err != nil {
		return
	}
	var completedCount, failedCount, pendingCount int
	for _, it := range batch.Items {
		switch it.Status {
		case store.ItemStatusCompleted:
			completedCount++
		case store.ItemStatusFailed, store.ItemStatusExpired, store.ItemStatusDeleted:
			failedCount++
		default:
			pendingCount++
		}
	}
	var newStatus string
	var completedAt *time.Time
	switch {
	case completedCount == len(batch.Items):
		newStatus = store.BatchStatusCompleted
		completedAt = &now
	case pendingCount == 0 && completedCount == 0:
		newStatus = store.BatchStatusFailed
	case completedCount > 0:
		newStatus = store.BatchStatusPartial
	default:
		newStatus = store.BatchStatusPending
	}
	if newStatus != batch.Status {
		_ = p.store.UpdateUploadBatchStatus(ctx, batchID, newStatus, now, completedAt)
	}
}

func (p *LocalPipeline) tryClaim(id string) bool {
	p.inFlightMu.Lock()
	defer p.inFlightMu.Unlock()
	if _, exists := p.inFlight[id]; exists {
		return false
	}
	p.inFlight[id] = struct{}{}
	return true
}

func (p *LocalPipeline) release(id string) {
	p.inFlightMu.Lock()
	delete(p.inFlight, id)
	p.inFlightMu.Unlock()
}

func isSinglePartMD5ETag(etag string) bool {
	clean := strings.Trim(strings.TrimSpace(etag), `"`)
	if len(clean) != 32 || strings.Contains(clean, "-") {
		return false
	}
	for _, c := range clean {
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}
