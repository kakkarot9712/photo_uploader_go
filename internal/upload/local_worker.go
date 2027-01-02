package upload

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"photo-vault/internal/gallery"
	"photo-vault/internal/staging"
	"photo-vault/internal/storage"
	"photo-vault/internal/store"
)

// MountVerifier is retained for constructor compatibility. The decoupled R2-only
// upload pipeline no longer triggers rclone or mergerfs operations.
type MountVerifier interface {
	CheckAvailable(ctx context.Context) error
	Refresh(ctx context.Context, objectKeys []string) error
	CheckMergerFSHealth(ctx context.Context) error
	ConfirmObjectReadable(ctx context.Context, mountRoot, objectKey string, expectedSize int64) (os.FileInfo, error)
	MountPath() string
	MergerFSPath() string
}

// AssetInspector is retained for constructor compatibility. The decoupled R2-only
// upload pipeline no longer polls Immich.
type AssetInspector interface {
	FindAssetByObjectKey(ctx context.Context, objectKey, externalLibPath string) (*gallery.AssetDetail, error)
	GetAsset(ctx context.Context, assetID string) (*gallery.AssetDetail, error)
	CheckThumbnailAvailable(ctx context.Context, assetID, size string) (available bool, supported bool, err error)
}

// PipelineConfig tunes the decoupled local-first R2 upload worker.
// Immich scanning, album syncing, timeouts, and local staging cleanup are no longer
// performed automatically by this worker.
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

// LocalPipeline orchestrates crash-recoverable, R2-only uploads from the hidden
// temp directory:
//
//  1. Verify temp file (outside mergerfs)
//  2. Upload temp file to Cloudflare R2
//  3. Verify object in R2 via HeadObject (size, content-type, checksums)
//  4. Atomically move verified file from temp directory -> local mergerfs staging dir
//  5. Mark COMPLETED and STOP (no rclone refresh, no Immich calls, no auto-cleanup)
//
// Manual cleanup is performed solely via FlushSafeStaging.
type LocalPipeline struct {
	store           *store.Store
	objectStore     storage.Store
	stagingMgr      *staging.Manager
	invalidateUsage func()
	logger          *slog.Logger
	cfg             PipelineConfig
	now             func() time.Time

	inFlightMu sync.Mutex
	inFlight   map[string]struct{}

	wakeCh   chan struct{}
	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}
	started  bool
	mu       sync.Mutex
}

var preR2LifecycleStates = []string{
	store.LifecycleStagedLocally,
	store.LifecycleUploadingToR2,
	store.LifecycleUploadedToR2,
}

// NewLocalPipeline constructs a new background R2-only LocalPipeline worker.
// Mounts, Immich, and gallery scheduler arguments are accepted for compatibility
// and intentionally unused so R2 uploads remain completely decoupled from Immich.
func NewLocalPipeline(
	st *store.Store,
	objStore storage.Store,
	stagingMgr *staging.Manager,
	_ MountVerifier,
	_ AssetInspector,
	_ GalleryScheduler,
	invalidateUsage func(),
	logger *slog.Logger,
	cfg PipelineConfig,
) *LocalPipeline {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 10 * time.Second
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
	if logger == nil {
		logger = slog.Default()
	}
	return &LocalPipeline{
		store:           st,
		objectStore:     objStore,
		stagingMgr:      stagingMgr,
		invalidateUsage: invalidateUsage,
		logger:          logger,
		cfg:             cfg,
		now:             func() time.Time { return time.Now().UTC() },
		inFlight:        make(map[string]struct{}),
		wakeCh:          make(chan struct{}, 1),
		stopCh:          make(chan struct{}),
		doneCh:          make(chan struct{}),
	}
}

// SetClock overrides the time source (used in tests).
func (p *LocalPipeline) SetClock(fn func() time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.now = fn
}

// Start launches the background R2 upload and recovery goroutine.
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

// Wake nudges the worker to process newly staged temp files immediately.
func (p *LocalPipeline) Wake() {
	select {
	case p.wakeCh <- struct{}{}:
	default:
	}
}

func (p *LocalPipeline) loop(ctx context.Context) {
	defer close(p.doneCh)
	p.logger.Info("local-first R2-only upload pipeline started",
		slog.Duration("poll_interval", p.cfg.PollInterval),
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

// StagingVerifyResult summarizes a manual re-verification pass of local-first staging files against R2.
type StagingVerifyResult struct {
	CheckedDBItems int `json:"checkedDbItems"`
	VerifiedInR2   int `json:"verifiedInR2"`
	RequeuedForR2  int `json:"requeuedForR2"`
	OrphansInR2    int `json:"orphansInR2"`
	OrphansOnDisk  int `json:"orphansOnDisk"`
	MissingLocal   int `json:"missingLocal"`
	FailedChecks   int `json:"failedChecks"`
}

// VerifyLocalStaging re-verifies all local-first DB items (including FAILED, pending,
// and COMPLETED items still sitting on disk) plus any untracked files in StagingPath
// against live Cloudflare R2.
//
//   - If an unverified item is already valid in R2, it is marked COMPLETED and published
//     from TempPath -> StagingPath if needed.
//   - If an item is missing or mismatched in R2 but its local file exists, it is
//     re-queued (STAGED_LOCALLY, retry_count=0) and the upload worker is woken.
//   - No files are ever deleted from local staging, temp storage, or R2.
func (p *LocalPipeline) VerifyLocalStaging(ctx context.Context) (StagingVerifyResult, error) {
	var res StagingVerifyResult
	if p.stagingMgr == nil {
		return res, errors.New("local staging is not enabled")
	}

	const (
		verifyMaxConcurrency = 8
		verifyTimeBudget     = 90 * time.Second
	)
	verifyCtx, cancel := context.WithTimeout(ctx, verifyTimeBudget)
	defer cancel()

	dbItems, err := p.store.ListLocalItemsForVerification(ctx, 5000)
	if err != nil {
		return res, fmt.Errorf("list local items for verification: %w", err)
	}

	seenKeys := make(map[string]struct{}, len(dbItems))
	var (
		resMu sync.Mutex
		wg    sync.WaitGroup
		sem   = make(chan struct{}, verifyMaxConcurrency)
	)

	for _, item := range dbItems {
		seenKeys[item.ObjectKey] = struct{}{}
		if verifyCtx.Err() != nil {
			resMu.Lock()
			res.FailedChecks++
			resMu.Unlock()
			continue
		}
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
			case <-verifyCtx.Done():
				resMu.Lock()
				res.FailedChecks++
				resMu.Unlock()
				return
			}

			resMu.Lock()
			res.CheckedDBItems++
			resMu.Unlock()

			info, headErr := p.objectStore.HeadObject(verifyCtx, it.ObjectKey)
			if headErr == nil && p.verifyR2Metadata(it, info) == nil {
				if it.R2VerifiedAt == nil || it.LifecycleState != store.LifecycleCompleted || p.stagingMgr.IsTempFile(it.LocalStagingPath) {
					p.markR2VerifiedAndPublish(ctx, it, info, 0)
				}
				resMu.Lock()
				res.VerifiedInR2++
				resMu.Unlock()
				return
			}
			if headErr != nil && !errors.Is(headErr, storage.ErrNotFound) {
				p.logger.Warn("manual staging verify HeadObject failed",
					slog.String("upload_id", it.ID),
					slog.String("error", headErr.Error()),
				)
				resMu.Lock()
				res.FailedChecks++
				resMu.Unlock()
				return
			}

			// Missing or metadata-mismatched in R2: check whether a local copy exists to re-queue.
			if _, srcPath, srcErr := p.verifySourceFile(it); srcErr == nil {
				now := p.now()
				it.LifecycleState = store.LifecycleStagedLocally
				it.Status = store.ItemStatusPending
				it.LocalStagingPath = srcPath
				it.R2VerifiedAt = nil
				it.R2UploadedAt = nil
				it.RetryCount = 0
				it.ErrorMsg = ""
				it.LastErrorDetail = ""
				it.NextAttemptAt = &now
				it.UpdatedAt = now
				if p.stagingMgr.IsTempFile(srcPath) {
					it.LocalCleanupStatus = store.CleanupStatusPending
				} else {
					it.LocalCleanupStatus = store.CleanupStatusStaged
				}
				if upErr := p.store.UpdateUploadItemLifecycle(ctx, it); upErr != nil {
					p.logger.Warn("failed to requeue local item during verification",
						slog.String("upload_id", it.ID),
						slog.String("error", upErr.Error()),
					)
					resMu.Lock()
					res.FailedChecks++
					resMu.Unlock()
					return
				}
				resMu.Lock()
				res.RequeuedForR2++
				resMu.Unlock()
				return
			}

			resMu.Lock()
			res.MissingLocal++
			resMu.Unlock()
		}(item)
	}
	wg.Wait()

	// Inspect untracked files sitting on disk under StagingPath (no DB row).
	if onDisk, listErr := p.stagingMgr.ListStagedFiles(verifyCtx); listErr == nil {
		for _, key := range onDisk {
			if _, already := seenKeys[key]; already {
				continue
			}
			if verifyCtx.Err() != nil {
				resMu.Lock()
				res.FailedChecks++
				resMu.Unlock()
				continue
			}
			wg.Add(1)
			go func(objectKey string) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-verifyCtx.Done():
					resMu.Lock()
					res.FailedChecks++
					resMu.Unlock()
					return
				}

				info, headErr := p.objectStore.HeadObject(verifyCtx, objectKey)
				if headErr == nil && info != nil && info.Size > 0 {
					if _, _, statErr := p.stagingMgr.VerifyStagedFile(p.objectStore.Prefix(), objectKey, info.Size); statErr == nil {
						resMu.Lock()
						res.OrphansInR2++
						resMu.Unlock()
						return
					}
				}
				if headErr != nil && !errors.Is(headErr, storage.ErrNotFound) {
					resMu.Lock()
					res.FailedChecks++
					resMu.Unlock()
					return
				}
				p.logger.Warn("untracked local-only staging file not verified in R2",
					slog.String("object_key", objectKey),
				)
				resMu.Lock()
				res.OrphansOnDisk++
				resMu.Unlock()
			}(key)
		}
		wg.Wait()
	}

	if res.RequeuedForR2 > 0 {
		p.Wake()
	}

	p.logger.Info("completed manual local staging verification",
		slog.Int("checked_db_items", res.CheckedDBItems),
		slog.Int("verified_in_r2", res.VerifiedInR2),
		slog.Int("requeued_for_r2", res.RequeuedForR2),
		slog.Int("orphans_in_r2", res.OrphansInR2),
		slog.Int("orphans_on_disk", res.OrphansOnDisk),
		slog.Int("missing_local", res.MissingLocal),
		slog.Int("failed_checks", res.FailedChecks),
	)
	return res, nil
}

// FlushSafeStaging removes truly orphaned inactive temp files (protecting any temp
// file referenced by an unverified DB item) and deletes ONLY local staged copies
// under StagingPath whose corresponding R2 object passes live HeadObject verification.
// Unverified files are strictly retained to prevent data loss.
func (p *LocalPipeline) FlushSafeStaging(ctx context.Context) (StagingFlushResult, error) {
	var res StagingFlushResult
	if p.stagingMgr == nil {
		return res, errors.New("local staging is not enabled")
	}

	// Never remove temp files that belong to pending/retrying/failed unverified uploads.
	protectedRaw, err := p.store.ListProtectedTempPaths(ctx)
	if err != nil {
		p.logger.Warn("failed to load protected temp paths; skipping orphan temp cleanup during flush",
			slog.String("error", err.Error()))
	} else {
		protected := make(map[string]struct{}, len(protectedRaw))
		for raw := range protectedRaw {
			protected[filepath.Clean(raw)] = struct{}{}
		}
		if removed, rmErr := p.stagingMgr.CleanupOrphanedTempFilesWithProtected(time.Minute, protected); rmErr != nil {
			p.logger.Warn("orphan temp file cleanup failed during staging flush", slog.String("error", rmErr.Error()))
		} else {
			res.TempFilesRemoved = removed
		}
	}

	// Bound total flush duration so the endpoint always returns a JSON summary cleanly.
	const (
		flushMaxConcurrency = 8
		flushTimeBudget     = 90 * time.Second
	)
	flushCtx, cancel := context.WithTimeout(ctx, flushTimeBudget)
	defer cancel()

	// 1. Collect all DB-tracked local items verified in R2 and still marked on disk.
	dbItems, err := p.store.ListFlushableStagedItems(ctx, 5000)
	if err != nil {
		return res, fmt.Errorf("list staged items for flush: %w", err)
	}

	unverifiedDBKeys := make(map[string]struct{})
	if unverifiedItems, uErr := p.store.ListItemsByLifecycleStates(ctx, append(append([]string(nil), preR2LifecycleStates...), store.LifecycleFailed), p.now().Add(365*24*time.Hour), 5000); uErr == nil {
		for _, it := range unverifiedItems {
			if it.R2VerifiedAt == nil {
				unverifiedDBKeys[it.ObjectKey] = struct{}{}
				if p.stagingMgr.IsTempFile(it.LocalStagingPath) {
					res.SkippedUnverifiedCount++
				}
			}
		}
	}

	seenKeys := make(map[string]struct{}, len(dbItems))
	var (
		resMu sync.Mutex
		wg    sync.WaitGroup
		sem   = make(chan struct{}, flushMaxConcurrency)
	)

	for _, item := range dbItems {
		seenKeys[item.ObjectKey] = struct{}{}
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

			info, headErr := p.objectStore.HeadObject(flushCtx, it.ObjectKey)
			if headErr != nil {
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

			if rmErr := p.stagingMgr.RemoveStagedFile(p.objectStore.Prefix(), it.ObjectKey); rmErr != nil {
				p.logger.Warn("failed to remove verified local staged file during flush",
					slog.String("upload_id", it.ID),
					slog.String("error", rmErr.Error()),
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
			if upErr := p.store.UpdateUploadItemLifecycle(ctx, it); upErr != nil {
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

	// 2. Also inspect any remaining files on disk under StagingPath (e.g. legacy or
	// externally placed files) and remove ONLY if live R2 HeadObject matches exact size.
	if onDisk, listErr := p.stagingMgr.ListStagedFiles(flushCtx); listErr == nil {
		for _, key := range onDisk {
			if _, already := seenKeys[key]; already {
				continue
			}
			if _, unverified := unverifiedDBKeys[key]; unverified {
				resMu.Lock()
				res.SkippedUnverifiedCount++
				resMu.Unlock()
				continue
			}
			if flushCtx.Err() != nil {
				resMu.Lock()
				res.SkippedUnverifiedCount++
				resMu.Unlock()
				continue
			}
			wg.Add(1)
			go func(objectKey string) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-flushCtx.Done():
					resMu.Lock()
					res.SkippedUnverifiedCount++
					resMu.Unlock()
					return
				}

				info, headErr := p.objectStore.HeadObject(flushCtx, objectKey)
				if headErr != nil || info == nil || info.Size <= 0 {
					resMu.Lock()
					res.SkippedUnverifiedCount++
					resMu.Unlock()
					return
				}
				localFI, _, statErr := p.stagingMgr.VerifyStagedFile(p.objectStore.Prefix(), objectKey, info.Size)
				if statErr != nil {
					resMu.Lock()
					res.SkippedUnverifiedCount++
					resMu.Unlock()
					return
				}
				if rmErr := p.stagingMgr.RemoveStagedFile(p.objectStore.Prefix(), objectKey); rmErr != nil {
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
			}(key)
		}
		wg.Wait()
	}

	p.logger.Info("flushed verified local staging files",
		slog.Int("removed_files", res.RemovedFiles),
		slog.Int64("freed_bytes", res.FreedBytes),
		slog.Int("temp_files_removed", res.TempFilesRemoved),
		slog.Int("skipped_unverified", res.SkippedUnverifiedCount),
		slog.Int("failed_count", res.FailedCount),
	)
	return res, nil
}

// RunOnce processes one bounded batch of pending R2 uploads/verifications/publishes.
// It never touches rclone, Immich, or removes staged files automatically.
func (p *LocalPipeline) RunOnce(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	now := p.now()
	preR2Items, err := p.store.ListItemsByLifecycleStates(ctx, preR2LifecycleStates, now, p.cfg.Concurrency*4)
	if err != nil {
		if ctx.Err() == nil {
			p.logger.Warn("failed to list pre-R2 local lifecycle items", slog.String("error", err.Error()))
		}
		return
	}
	if len(preR2Items) == 0 {
		return
	}

	p.runItemsConcurrently(ctx, preR2Items)

	if ctx.Err() == nil {
		if readyPre, rErr := p.store.ListItemsByLifecycleStates(ctx, preR2LifecycleStates, p.now(), 1); rErr == nil && len(readyPre) > 0 {
			p.Wake()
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

func (p *LocalPipeline) advanceItem(ctx context.Context, item store.UploadItem) {
	if p.stagingMgr == nil {
		return
	}
	switch item.LifecycleState {
	case store.LifecycleStagedLocally:
		p.stepUploadToR2(ctx, item)
	case store.LifecycleUploadingToR2:
		p.stepRecoverUploadingToR2(ctx, item)
	case store.LifecycleUploadedToR2:
		p.stepVerifyR2(ctx, item)
	}
}

func (p *LocalPipeline) verifySourceFile(item store.UploadItem) (os.FileInfo, string, error) {
	if p.stagingMgr.IsTempFile(item.LocalStagingPath) {
		fi, err := p.stagingMgr.VerifyTempFile(item.LocalStagingPath, item.DeclaredSize)
		return fi, item.LocalStagingPath, err
	}
	// Legacy compatibility for in-flight items staged directly into StagingPath before upgrade.
	return p.stagingMgr.VerifyStagedFile(p.objectStore.Prefix(), item.ObjectKey, item.DeclaredSize)
}

func (p *LocalPipeline) stepUploadToR2(ctx context.Context, item store.UploadItem) {
	uploader, ok := p.objectStore.(storage.ObjectUploader)
	if !ok {
		p.scheduleRetry(ctx, item, "object store does not support direct file upload")
		return
	}

	// Idempotency guard: if the object is already in R2 with matching metadata, skip PutFile.
	if existing, headErr := p.objectStore.HeadObject(ctx, item.ObjectKey); headErr == nil && p.verifyR2Metadata(item, existing) == nil {
		p.logger.Info("r2 object already exists; skipping duplicate upload",
			slog.String("upload_id", item.ID),
		)
		p.markR2VerifiedAndPublish(ctx, item, existing, 0)
		return
	}

	_, srcPath, err := p.verifySourceFile(item)
	if err != nil {
		p.logger.Warn("local source file verification failed before R2 upload; retrying",
			slog.String("upload_id", item.ID),
			slog.String("error", err.Error()),
		)
		p.scheduleRetry(ctx, item, "source file verification failed before R2 upload: "+err.Error())
		return
	}

	now := p.now()
	item.LifecycleState = store.LifecycleUploadingToR2
	item.LocalStagingPath = srcPath
	item.UpdatedAt = now
	if err := p.store.UpdateUploadItemLifecycle(ctx, item); err != nil {
		return
	}

	start := p.now()
	res, err := uploader.PutFile(ctx, item.ObjectKey, srcPath, item.ContentType, item.DeclaredSize, item.ChecksumSHA256)
	dur := p.now().Sub(start)
	if err != nil {
		p.logger.Warn("r2 upload from temp staging failed; keeping file hidden in temp and retrying",
			slog.String("upload_id", item.ID),
			slog.Duration("duration", dur),
			slog.Int("retry_count", item.RetryCount+1),
			slog.String("error", err.Error()),
		)
		p.scheduleRetry(ctx, item, "R2 upload failed: "+err.Error())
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

	p.logger.Info("r2 upload from temp staging succeeded",
		slog.String("upload_id", item.ID),
		slog.Int64("size_bytes", actual),
		slog.Duration("duration", dur),
	)

	// Immediately proceed to verification + publish in the same turn.
	p.stepVerifyR2(ctx, item)
}

func (p *LocalPipeline) stepRecoverUploadingToR2(ctx context.Context, item store.UploadItem) {
	// Before re-uploading after a crash/restart, check whether R2 already has the object.
	info, err := p.objectStore.HeadObject(ctx, item.ObjectKey)
	if err == nil && p.verifyR2Metadata(item, info) == nil {
		p.markR2VerifiedAndPublish(ctx, item, info, 0)
		return
	}
	// Otherwise safely re-upload from the intact local temp/staged copy.
	p.stepUploadToR2(ctx, item)
}

func (p *LocalPipeline) stepVerifyR2(ctx context.Context, item store.UploadItem) {
	start := p.now()
	info, err := p.objectStore.HeadObject(ctx, item.ObjectKey)
	dur := p.now().Sub(start)
	if err != nil {
		p.logger.Warn("r2 verification HeadObject failed; retaining temp file and retrying",
			slog.String("upload_id", item.ID),
			slog.Duration("duration", dur),
			slog.String("error", err.Error()),
		)
		if errors.Is(err, storage.ErrNotFound) {
			item.LifecycleState = store.LifecycleStagedLocally
		}
		p.scheduleRetry(ctx, item, "R2 verification failed: "+err.Error())
		return
	}

	if vErr := p.verifyR2Metadata(item, info); vErr != nil {
		p.logger.Warn("r2 verification metadata mismatch; retaining temp file and retrying",
			slog.String("upload_id", item.ID),
			slog.Duration("duration", dur),
			slog.String("error", vErr.Error()),
		)
		p.scheduleRetry(ctx, item, "R2 verification mismatch: "+vErr.Error())
		return
	}

	p.markR2VerifiedAndPublish(ctx, item, info, dur)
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
	if item.ChecksumMD5 != "" && isSinglePartMD5ETag(info.ETag) {
		if !strings.EqualFold(info.ETag, item.ChecksumMD5) {
			return fmt.Errorf("single-part ETag MD5 mismatch")
		}
	}
	return nil
}

// markR2VerifiedAndPublish atomically moves the verified temp file into the
// mergerfs-visible local staging directory ONLY AFTER R2 verification succeeds,
// marks the upload COMPLETED, and stops without touching Immich or rclone.
func (p *LocalPipeline) markR2VerifiedAndPublish(ctx context.Context, item store.UploadItem, info *storage.ObjectInfo, dur time.Duration) {
	now := p.now()
	actual := info.Size
	item.ActualSize = &actual
	item.ETag = info.ETag
	item.R2VerifiedAt = &now

	if p.stagingMgr.IsTempFile(item.LocalStagingPath) {
		destPath, modTime, pubErr := p.stagingMgr.PublishTempFile(
			p.objectStore.Prefix(),
			item.ObjectKey,
			item.LocalStagingPath,
			item.DeclaredSize,
		)
		if pubErr != nil {
			p.logger.Warn("r2 verified but failed to move temp file into local staging; retrying publish",
				slog.String("upload_id", item.ID),
				slog.String("error", pubErr.Error()),
			)
			item.LifecycleState = store.LifecycleUploadedToR2
			p.scheduleRetry(ctx, item, "failed to publish verified file to local staging: "+pubErr.Error())
			return
		}
		item.LocalStagingPath = destPath
		modUnix := modTime.UTC().Unix()
		item.ModTimeUnix = &modUnix
	}

	item.Status = store.ItemStatusCompleted
	item.ErrorMsg = ""
	item.LastErrorDetail = ""
	item.RetryCount = 0
	item.LifecycleState = store.LifecycleCompleted
	item.LocalCleanupStatus = store.CleanupStatusStaged
	item.ThumbnailStatus = store.ThumbnailStatusUnknown
	item.NextAttemptAt = nil
	item.UpdatedAt = now

	if err := p.store.UpdateUploadItemLifecycle(ctx, item); err != nil {
		p.logger.Error("failed to persist COMPLETED state after R2 verification",
			slog.String("upload_id", item.ID),
			slog.String("error", err.Error()),
		)
		return
	}
	if p.invalidateUsage != nil {
		p.invalidateUsage()
	}
	p.reconcileBatchStatus(ctx, item.BatchID, now)

	p.logger.Info("r2 upload verified and published to local staging",
		slog.String("upload_id", item.ID),
		slog.Int64("size_bytes", actual),
		slog.Duration("verify_duration", dur),
	)
}

func (p *LocalPipeline) scheduleRetry(ctx context.Context, item store.UploadItem, detail string) {
	now := p.now()
	item.RetryCount++
	item.LastErrorDetail = detail
	next := now.Add(p.computeRetryDelay(item.RetryCount))
	item.NextAttemptAt = &next
	item.UpdatedAt = now
	_ = p.store.UpdateUploadItemLifecycle(ctx, item)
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
