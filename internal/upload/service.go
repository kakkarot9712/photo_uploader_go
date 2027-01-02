// Package upload implements the direct-to-R2 presigned upload batch lifecycle,
// server-side verification (HeadObject + ranged magic-byte checks), quota
// enforcement, and cached storage usage statistics.
package upload

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"photo-vault/internal/staging"
	"photo-vault/internal/storage"
	"photo-vault/internal/store"
	"photo-vault/internal/sysstats"
)

const (
	magicByteRangeEnd    int64 = 63
	verifyMaxConcurrency       = 4
	defaultCacheTTL            = 5 * time.Minute
)

// ValidationError represents a client-facing validation failure (HTTP 400).
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// QuotaExceededError indicates the upload batch would exceed MAX_STORAGE_GB (HTTP 507).
type QuotaExceededError struct {
	Message string
}

func (e *QuotaExceededError) Error() string { return e.Message }

// CapacityError indicates local staging disk capacity is temporarily exhausted (HTTP 507).
type CapacityError struct {
	Message string
}

func (e *CapacityError) Error() string { return e.Message }

// ConcurrencyError indicates local staging concurrency limit is reached (HTTP 429).
type ConcurrencyError struct {
	Message string
}

func (e *ConcurrencyError) Error() string { return e.Message }

// ConflictError indicates an upload item already exists or cannot be overwritten (HTTP 409).
type ConflictError struct {
	Message string
}

func (e *ConflictError) Error() string { return e.Message }

// RcloneCacheFlusher is optionally implemented by gallery.RcloneClient to drop
// rclone's in-memory VFS directory metadata cache on explicit operator request.
type RcloneCacheFlusher interface {
	Forget(ctx context.Context, objectKeys []string) error
}

// StagingFlushResponse is returned by POST /api/v1/storage/staging/flush.
type StagingFlushResponse struct {
	OK                     bool                   `json:"ok"`
	RemovedFiles           int                    `json:"removedFiles"`
	FreedBytes             int64                  `json:"freedBytes"`
	TempFilesRemoved       int                    `json:"tempFilesRemoved"`
	SkippedUnverifiedCount int                    `json:"skippedUnverifiedCount"`
	FailedCount            int                    `json:"failedCount"`
	Status                 *StagingStatusResponse `json:"status,omitempty"`
}

// StagingVerifyResponse is returned by POST /api/v1/storage/staging/verify.
type StagingVerifyResponse struct {
	OK             bool                   `json:"ok"`
	CheckedDBItems int                    `json:"checkedDbItems"`
	VerifiedInR2   int                    `json:"verifiedInR2"`
	RequeuedForR2  int                    `json:"requeuedForR2"`
	OrphansInR2    int                    `json:"orphansInR2"`
	OrphansOnDisk  int                    `json:"orphansOnDisk"`
	MissingLocal   int                    `json:"missingLocal"`
	FailedChecks   int                    `json:"failedChecks"`
	Status         *StagingStatusResponse `json:"status,omitempty"`
}

// MemoryFlushResponse is returned by POST /api/v1/storage/memory/flush.
type MemoryFlushResponse struct {
	OK                 bool               `json:"ok"`
	FreedGoHeapBytes   int64              `json:"freedGoHeapBytes"`
	RcloneCacheCleared bool               `json:"rcloneCacheCleared"`
	RcloneError        string             `json:"rcloneError,omitempty"`
	Memory             *sysstats.Snapshot `json:"memory,omitempty"`
}

// StagingStatusResponse wraps local staging metrics for GET /api/v1/storage/staging.
type StagingStatusResponse struct {
	Enabled bool                `json:"enabled"`
	Staging StagingStatsPayload `json:"staging"`
	Memory  *sysstats.Snapshot  `json:"memory,omitempty"`
}

// StagingStatsPayload mirrors the JSON contract for local staging capacity & lifecycle counts.
type StagingStatsPayload struct {
	UsedBytes           int64  `json:"usedBytes"`
	MaxBytes            int64  `json:"maxBytes"`
	FreeBytes           int64  `json:"freeBytes,omitempty"`
	MinFreeBytes        int64  `json:"minFreeBytes,omitempty"`
	PendingFiles        int64  `json:"pendingFiles"`
	ProcessingFiles     int64  `json:"processingFiles"`
	CleanupPendingFiles int64  `json:"cleanupPendingFiles"`
	RetainedFiles       int64  `json:"retainedFiles,omitempty"`
	FailedFiles         int64  `json:"failedFiles,omitempty"`
	TempFiles           int64  `json:"tempFiles,omitempty"`
	Healthy             bool   `json:"healthy"`
	UnhealthyReason     string `json:"unhealthyReason,omitempty"`
}

// GalleryScheduler is implemented by gallery.Worker.
type GalleryScheduler interface {
	RequestSync(ctx context.Context, reason string, affectedKeys []string) error
}

// GalleryAlbumQueuer is optionally implemented by GalleryScheduler backends that
// persist album-sync keys without triggering a scan mid-upload (multi-chunk uploads).
type GalleryAlbumQueuer interface {
	QueueAlbumKeys(ctx context.Context, keys []string) error
}

// Config configures upload validation, quota, and presign policy.
type Config struct {
	MaxUploadSizeBytes int64
	MaxBatchSize       int
	MaxStorageBytes    int64
	PresignedURLTTL    time.Duration
	AllowedMIMETypes   []string
	UsageCacheTTL      time.Duration
}

// CreateFileRequest describes one file requested for upload in a batch.
type CreateFileRequest struct {
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
	Folder      string `json:"folder,omitempty"`
}

// PresignedFile describes the upload target details returned to the client.
type PresignedFile struct {
	UploadID       string            `json:"uploadId"`
	ObjectKey      string            `json:"objectKey"`
	UploadMode     string            `json:"uploadMode,omitempty"`
	UploadURL      string            `json:"uploadUrl"`
	LocalUploadURL string            `json:"localUploadUrl,omitempty"`
	Method         string            `json:"method"`
	Headers        map[string]string `json:"headers"`
	ExpiresAt      time.Time         `json:"expiresAt"`
	Skipped        bool              `json:"skipped,omitempty"`
	SkipReason     string            `json:"skipReason,omitempty"`
}

// CreateBatchResponse is returned by POST /api/v1/uploads/batches.
type CreateBatchResponse struct {
	BatchID    string          `json:"batchId"`
	UploadMode string          `json:"uploadMode,omitempty"`
	Files      []PresignedFile `json:"files"`
}

// ItemStatusView represents a single upload item's persisted state.
type ItemStatusView struct {
	UploadID           string     `json:"uploadId"`
	ObjectKey          string     `json:"objectKey"`
	PhotoID            string     `json:"photoId,omitempty"`
	OriginalFilename   string     `json:"originalFilename"`
	ContentType        string     `json:"contentType"`
	DeclaredSize       int64      `json:"declaredSize"`
	ActualSize         *int64     `json:"actualSize,omitempty"`
	Status             string     `json:"status"`
	UploadMode         string     `json:"uploadMode,omitempty"`
	LifecycleState     string     `json:"lifecycleState,omitempty"`
	LocalStagingStatus string     `json:"localStagingStatus,omitempty"`
	R2UploadStatus     string     `json:"r2UploadStatus,omitempty"`
	ImmichSyncStatus   string     `json:"immichSyncStatus,omitempty"`
	ThumbnailStatus    string     `json:"thumbnailStatus,omitempty"`
	LocalCleanupStatus string     `json:"localCleanupStatus,omitempty"`
	ImmichAssetID      string     `json:"immichAssetId,omitempty"`
	ChecksumSHA256     string     `json:"checksumSha256,omitempty"`
	RetryCount         int        `json:"retryCount,omitempty"`
	CleanupEligibleAt  *time.Time `json:"cleanupEligibleAt,omitempty"`
	Error              string     `json:"error,omitempty"`
	ExpiresAt          time.Time  `json:"expiresAt"`
	UpdatedAt          time.Time  `json:"updatedAt"`
}

// BatchStatusView is returned by GET /api/v1/uploads/batches/{batchId}.
type BatchStatusView struct {
	BatchID     string           `json:"batchId"`
	Status      string           `json:"status"`
	CreatedAt   time.Time        `json:"createdAt"`
	UpdatedAt   time.Time        `json:"updatedAt"`
	CompletedAt *time.Time       `json:"completedAt,omitempty"`
	Items       []ItemStatusView `json:"items"`
}

// CompleteBatchResponse is returned by POST /api/v1/uploads/batches/{batchId}/complete.
type CompleteBatchResponse struct {
	BatchID              string           `json:"batchId"`
	Status               string           `json:"status"`
	CompletedCount       int              `json:"completedCount"`
	FailedCount          int              `json:"failedCount"`
	PendingCount         int              `json:"pendingCount"`
	GallerySyncScheduled bool             `json:"gallerySyncScheduled"`
	GallerySyncError     string           `json:"gallerySyncError,omitempty"`
	Items                []ItemStatusView `json:"items"`
}

// UsageReport is returned by GET /api/v1/storage/usage.
type UsageReport struct {
	TotalBytes         int64     `json:"totalBytes"`
	ObjectCount        int64     `json:"objectCount"`
	QuotaBytes         int64     `json:"quotaBytes"`
	RemainingBytes     int64     `json:"remainingBytes"`
	ReservedBytes      int64     `json:"reservedBytes"`
	PendingUploadCount int64     `json:"pendingUploadCount"`
	CachedAt           time.Time `json:"cachedAt"`
}

// RefreshBatchResponse is returned by POST /api/v1/uploads/batches/{batchId}/refresh.
type RefreshBatchResponse struct {
	BatchID string          `json:"batchId"`
	Files   []PresignedFile `json:"files"`
}

// Service coordinates upload batches, verification, and storage usage caching.
type Service struct {
	store         *store.Store
	objectStore   storage.Store
	gallery       GalleryScheduler
	stagingMgr    *staging.Manager
	pipeline      *LocalPipeline
	memStats      *sysstats.Collector
	rcloneFlusher RcloneCacheFlusher
	logger        *slog.Logger
	cfg           Config
	allowedMIME   map[string]struct{}
	now           func() time.Time

	quotaMu sync.Mutex

	cacheMu          sync.Mutex
	cachedUsage      *storage.UsageStats
	cachedAt         time.Time
	usageRefreshing  bool
	stagingCached    *StagingStatusResponse
	stagingCachedAt  time.Time
	onUsageRefreshed func()
}

// NewService constructs a new upload Service.
func NewService(
	st *store.Store,
	objStore storage.Store,
	gal GalleryScheduler,
	logger *slog.Logger,
	cfg Config,
) *Service {
	allowed := make(map[string]struct{}, len(cfg.AllowedMIMETypes))
	for _, m := range cfg.AllowedMIMETypes {
		allowed[strings.ToLower(strings.TrimSpace(m))] = struct{}{}
	}
	if cfg.UsageCacheTTL == 0 {
		cfg.UsageCacheTTL = defaultCacheTTL
	}
	return &Service{
		store:       st,
		objectStore: objStore,
		gallery:     gal,
		memStats:    sysstats.NewCollector(),
		logger:      logger,
		cfg:         cfg,
		allowedMIME: allowed,
		now:         func() time.Time { return time.Now().UTC() },
	}
}

// SetClock overrides the time source (used in tests).
func (s *Service) SetClock(fn func() time.Time) {
	s.now = fn
}

// SetOnUsageRefreshed registers an optional callback invoked after a background
// R2 usage refresh completes (used to push updated dashboard WebSocket frames).
func (s *Service) SetOnUsageRefreshed(fn func()) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.onUsageRefreshed = fn
}

// GetCachedUsageSnapshot returns the cached UsageReport immediately without
// blocking on R2 WAN calls, and triggers at most one background refresh when the
// cache is empty or stale. If no cached snapshot exists yet, returns nil and
// starts the background refresh immediately.
func (s *Service) GetCachedUsageSnapshot(ctx context.Context) *UsageReport {
	now := s.now()
	s.cacheMu.Lock()
	hasCached := s.cachedUsage != nil
	fresh := hasCached && now.Sub(s.cachedAt) < s.cfg.UsageCacheTTL
	var cachedCopy storage.UsageStats
	var cachedAt time.Time
	if hasCached {
		cachedCopy = *s.cachedUsage
		cachedAt = s.cachedAt
	}
	shouldRefresh := !fresh && !s.usageRefreshing
	if shouldRefresh {
		s.usageRefreshing = true
	}
	s.cacheMu.Unlock()

	if shouldRefresh {
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			stats, err := s.objectStore.CalculateUsage(bgCtx)
			s.cacheMu.Lock()
			s.usageRefreshing = false
			cb := s.onUsageRefreshed
			if err == nil && stats != nil {
				s.cachedUsage = stats
				s.cachedAt = s.now()
			}
			s.cacheMu.Unlock()
			if err != nil {
				s.logger.Debug("background storage usage refresh failed", slog.String("error", err.Error()))
				return
			}
			if cb != nil {
				cb()
			}
		}()
	}

	if !hasCached {
		return nil
	}
	reserved, _ := s.store.ReservedBytes(ctx, now)
	pendingCount, _ := s.store.CountPendingItems(ctx, now)
	remaining := s.cfg.MaxStorageBytes - cachedCopy.TotalBytes - reserved
	if remaining < 0 {
		remaining = 0
	}
	return &UsageReport{
		TotalBytes:         cachedCopy.TotalBytes,
		ObjectCount:        cachedCopy.ObjectCount,
		QuotaBytes:         s.cfg.MaxStorageBytes,
		RemainingBytes:     remaining,
		ReservedBytes:      reserved,
		PendingUploadCount: pendingCount,
		CachedAt:           cachedAt,
	}
}

// GetStagingStatsCached returns staging stats cached briefly (3s) so frequent
// dashboard WebSocket broadcasts avoid repeatedly walking /mnt/photo-staging.
func (s *Service) GetStagingStatsCached(ctx context.Context) (*StagingStatusResponse, error) {
	now := s.now()
	s.cacheMu.Lock()
	if s.stagingCached != nil && now.Sub(s.stagingCachedAt) < 3*time.Second {
		cp := *s.stagingCached
		s.cacheMu.Unlock()
		return &cp, nil
	}
	s.cacheMu.Unlock()

	resp, err := s.GetStagingStats(ctx)
	if err != nil {
		return nil, err
	}
	s.cacheMu.Lock()
	cp := *resp
	s.stagingCached = &cp
	s.stagingCachedAt = now
	s.cacheMu.Unlock()
	return resp, nil
}

// InvalidateStagingCache clears the short-lived staging stats cache.
func (s *Service) InvalidateStagingCache() {
	s.cacheMu.Lock()
	s.stagingCached = nil
	s.stagingCachedAt = time.Time{}
	s.cacheMu.Unlock()
}

// SetLocalStaging attaches the local-first staging manager and background pipeline worker.
func (s *Service) SetLocalStaging(mgr *staging.Manager, pipeline *LocalPipeline) {
	s.stagingMgr = mgr
	s.pipeline = pipeline
}

// SetMemoryCollector overrides the default host/process memory stats collector.
func (s *Service) SetMemoryCollector(collector *sysstats.Collector) {
	s.memStats = collector
}

// SetRcloneCacheFlusher attaches an optional rclone RC client for flushing VFS metadata cache.
func (s *Service) SetRcloneCacheFlusher(flusher RcloneCacheFlusher) {
	s.rcloneFlusher = flusher
}

// FlushMemory triggers Go garbage collection + FreeOSMemory to release unused heap pages
// back to the OS, and optionally clears rclone's in-memory VFS metadata cache.
// It never deletes local staged photo files or modifies kernel page caches.
func (s *Service) FlushMemory(ctx context.Context, clearRcloneCache bool) MemoryFlushResponse {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	runtime.GC()
	debug.FreeOSMemory()
	runtime.ReadMemStats(&after)

	var freed int64
	if before.HeapInuse > after.HeapInuse {
		freed = int64(before.HeapInuse - after.HeapInuse)
	}

	resp := MemoryFlushResponse{
		OK:               true,
		FreedGoHeapBytes: freed,
	}
	if clearRcloneCache {
		if s.rcloneFlusher == nil {
			resp.RcloneError = "rclone cache flush unavailable"
		} else if err := s.rcloneFlusher.Forget(ctx, nil); err != nil {
			resp.RcloneError = "failed to clear rclone VFS cache: " + err.Error()
			s.logger.Warn("rclone vfs/forget during memory flush failed", slog.String("error", err.Error()))
		} else {
			resp.RcloneCacheCleared = true
		}
	}

	if s.memStats != nil {
		snap := s.memStats.ForceRecordAndSnapshot()
		resp.Memory = &snap
	}
	s.logger.Info("flushed local process memory",
		slog.Int64("freed_go_heap_bytes", freed),
		slog.Bool("rclone_cache_cleared", resp.RcloneCacheCleared),
	)
	return resp
}

// VerifyStaging re-verifies all local-first staging files against live R2 and
// re-queues any missing or mismatched items whose local copy still exists.
func (s *Service) VerifyStaging(ctx context.Context) (*StagingVerifyResponse, error) {
	if s.stagingMgr == nil || s.pipeline == nil {
		return nil, &ValidationError{Message: "local staging is not enabled"}
	}
	res, err := s.pipeline.VerifyLocalStaging(ctx)
	if err != nil {
		return nil, err
	}
	s.InvalidateStagingCache()
	status, _ := s.GetStagingStats(ctx)
	return &StagingVerifyResponse{
		OK:             res.FailedChecks == 0 && res.MissingLocal == 0 && res.OrphansOnDisk == 0,
		CheckedDBItems: res.CheckedDBItems,
		VerifiedInR2:   res.VerifiedInR2,
		RequeuedForR2:  res.RequeuedForR2,
		OrphansInR2:    res.OrphansInR2,
		OrphansOnDisk:  res.OrphansOnDisk,
		MissingLocal:   res.MissingLocal,
		FailedChecks:   res.FailedChecks,
		Status:         status,
	}, nil
}

// FlushStaging removes inactive temp files and R2-verified local staged copies,
// keeping any unverified or in-flight photos safely on disk.
func (s *Service) FlushStaging(ctx context.Context) (*StagingFlushResponse, error) {
	if s.stagingMgr == nil || s.pipeline == nil {
		return nil, &ValidationError{Message: "local staging is not enabled"}
	}
	res, err := s.pipeline.FlushSafeStaging(ctx)
	if err != nil {
		return nil, err
	}
	s.InvalidateStagingCache()
	status, _ := s.GetStagingStats(ctx)
	return &StagingFlushResponse{
		OK:                     res.FailedCount == 0,
		RemovedFiles:           res.RemovedFiles,
		FreedBytes:             res.FreedBytes,
		TempFilesRemoved:       res.TempFilesRemoved,
		SkippedUnverifiedCount: res.SkippedUnverifiedCount,
		FailedCount:            res.FailedCount,
		Status:                 status,
	}, nil
}

// SampleMemoryStats captures a memory stats point into the ring buffer.
func (s *Service) SampleMemoryStats() {
	if s.memStats != nil {
		_ = s.memStats.RecordAndSnapshot()
	}
}

// LocalStagingEnabled reports whether backend local-first staging is configured and active.
func (s *Service) LocalStagingEnabled() bool {
	return s.stagingMgr != nil
}

// LocalStagingMaxConcurrent returns the server's concurrent staging upload limit, or 0 if disabled.
func (s *Service) LocalStagingMaxConcurrent() int {
	if s.stagingMgr == nil {
		return 0
	}
	return s.stagingMgr.MaxConcurrent()
}

// Policy returns a copy of the upload policy configuration.
func (s *Service) Policy() Config {
	mimes := make([]string, len(s.cfg.AllowedMIMETypes))
	copy(mimes, s.cfg.AllowedMIMETypes)
	cp := s.cfg
	cp.AllowedMIMETypes = mimes
	return cp
}

// CreateBatch validates upload requests, reserves storage quota, generates unique keys
// and presigned PUT URLs (plus local upload URLs when staging is enabled), and persists
// the batch atomically.
func (s *Service) CreateBatch(ctx context.Context, files []CreateFileRequest) (*CreateBatchResponse, error) {
	return s.CreateBatchWithMode(ctx, files, "")
}

// CreateBatchWithMode creates a batch for either direct-to-R2 presigned uploads ("remote")
// or backend local-first staged uploads ("local"). Empty mode preserves backwards compatibility
// while advertising localUploadUrl when local staging is enabled.
func (s *Service) CreateBatchWithMode(ctx context.Context, files []CreateFileRequest, requestedMode string) (*CreateBatchResponse, error) {
	mode := strings.ToLower(strings.TrimSpace(requestedMode))
	switch mode {
	case "", store.UploadModeRemote:
		mode = store.UploadModeRemote
	case store.UploadModeLocal:
		if s.stagingMgr == nil {
			return nil, &ValidationError{Message: "local staging upload mode is not enabled on this server"}
		}
	default:
		return nil, &ValidationError{Message: fmt.Sprintf("unsupported uploadMode %q (expected \"local\" or \"remote\")", requestedMode)}
	}
	if len(files) == 0 {
		return nil, &ValidationError{Message: "at least one file is required"}
	}
	if len(files) > s.cfg.MaxBatchSize {
		return nil, &ValidationError{Message: fmt.Sprintf("batch size %d exceeds maximum %d", len(files), s.cfg.MaxBatchSize)}
	}

	var batchTotal int64
	normalized := make([]CreateFileRequest, len(files))
	for i, f := range files {
		sanitized, err := storage.SanitizeFilename(f.Filename)
		if err != nil {
			return nil, &ValidationError{Message: fmt.Sprintf("file[%d]: %v", i, err)}
		}
		mt := normalizeMIME(f.ContentType)
		if _, ok := s.allowedMIME[mt]; !ok {
			return nil, &ValidationError{Message: fmt.Sprintf("file[%d]: unsupported content type %q", i, f.ContentType)}
		}
		if err := storage.ValidateExtensionForMIME(sanitized, mt); err != nil {
			return nil, &ValidationError{Message: fmt.Sprintf("file[%d]: %v", i, err)}
		}
		if f.Size <= 0 {
			return nil, &ValidationError{Message: fmt.Sprintf("file[%d]: size must be positive", i)}
		}
		if f.Size > s.cfg.MaxUploadSizeBytes {
			return nil, &ValidationError{Message: fmt.Sprintf("file[%d]: size %d exceeds maximum %d bytes", i, f.Size, s.cfg.MaxUploadSizeBytes)}
		}
		normFolder, err := storage.NormalizeRelativePrefix(f.Folder)
		if err != nil {
			return nil, &ValidationError{Message: fmt.Sprintf("file[%d]: %v", i, err)}
		}
		batchTotal += f.Size
		normalized[i] = CreateFileRequest{
			Filename:    sanitized,
			ContentType: mt,
			Size:        f.Size,
			Folder:      normFolder,
		}
	}

	now := s.now()
	seenBatchKeys := make(map[string]struct{}, len(normalized))
	skipReasons := make([]string, len(normalized))
	resolvedKeys := make([]string, len(normalized))
	existingKeys := make([]string, len(normalized))
	var uploadTotal int64

	// 1. Preload existing R2 keys in one paginated ListPrefix call per unique target folder
	// (instead of N sequential WAN HeadObject calls that can exceed request timeouts on large batches).
	// Also matches legacy UUID-prefixed objects already in the same folder.
	targetRelFolders := make(map[string]struct{}, len(normalized))
	for i, f := range normalized {
		objectKey, err := storage.GenerateObjectKeyInFolder(s.objectStore.Prefix(), f.Folder, f.Filename, f.ContentType, now)
		if err != nil {
			return nil, fmt.Errorf("generate object key: %w", err)
		}
		resolvedKeys[i] = objectKey
		rel := strings.TrimPrefix(objectKey, s.objectStore.Prefix())
		relDir := ""
		if idx := strings.LastIndexByte(rel, '/'); idx >= 0 {
			relDir = rel[:idx+1]
		}
		targetRelFolders[relDir] = struct{}{}
	}

	r2Existing := s.listExistingKeysForFolders(ctx, targetRelFolders)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	for i, f := range normalized {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		objectKey := resolvedKeys[i]

		if _, dup := seenBatchKeys[objectKey]; dup {
			skipReasons[i] = "duplicate_in_batch"
			existingKeys[i] = objectKey
			continue
		}
		seenBatchKeys[objectKey] = struct{}{}

		// Check preloaded R2 listing (both exact deterministic key and legacy UUID-prefixed key).
		if r2Existing != nil {
			if matchedKey, found := r2Existing[objectKey]; found {
				skipReasons[i] = "already_exists"
				existingKeys[i] = matchedKey
				continue
			}
		} else {
			// Fallback for stores without PrefixLister (e.g. simple mocks) or if ListPrefix failed.
			if _, headErr := s.objectStore.HeadObject(ctx, objectKey); headErr == nil {
				skipReasons[i] = "already_exists"
				existingKeys[i] = objectKey
				continue
			} else if ctx.Err() != nil {
				return nil, ctx.Err()
			} else if !errors.Is(headErr, storage.ErrNotFound) {
				s.logger.Warn("duplicate check HeadObject failed; falling back to SQLite",
					slog.String("object_key", objectKey),
					slog.String("error", headErr.Error()),
				)
			}
		}

		// 2. Check SQLite for in-flight uploads or legacy UUID-prefixed completed copies in the same folder.
		dirPrefix := ""
		if idx := strings.LastIndexByte(objectKey, '/'); idx >= 0 {
			dirPrefix = objectKey[:idx+1]
		}
		if dups, dupErr := s.store.FindDuplicateUploadItems(ctx, objectKey, dirPrefix, f.Filename); dupErr == nil {
			for _, dup := range dups {
				if dup.Status == store.ItemStatusPending {
					activeLocal := dup.UploadMode == store.UploadModeLocal &&
						(dup.LifecycleState == store.LifecycleStagedLocally ||
							dup.LifecycleState == store.LifecycleUploadingToR2 ||
							dup.LifecycleState == store.LifecycleUploadedToR2)
					if activeLocal || now.Before(dup.ExpiresAt) {
						skipReasons[i] = "already_queued"
						existingKeys[i] = dup.ObjectKey
						break
					}
					continue
				}
				if dup.Status == store.ItemStatusCompleted && dup.ObjectKey != objectKey {
					if r2Existing != nil {
						if _, found := r2Existing[dup.ObjectKey]; found {
							skipReasons[i] = "already_exists"
							existingKeys[i] = dup.ObjectKey
							break
						}
					} else if _, headErr := s.objectStore.HeadObject(ctx, dup.ObjectKey); headErr == nil {
						skipReasons[i] = "already_exists"
						existingKeys[i] = dup.ObjectKey
						break
					} else if ctx.Err() != nil {
						return nil, ctx.Err()
					}
				}
			}
		} else if ctx.Err() != nil {
			return nil, ctx.Err()
		} else {
			s.logger.Warn("duplicate check SQLite lookup failed",
				slog.String("object_key", objectKey),
				slog.String("error", dupErr.Error()),
			)
		}

		if skipReasons[i] == "" {
			uploadTotal += f.Size
		}
	}

	batchID := uuid.NewString()
	items := make([]store.UploadItem, 0, len(normalized))
	presignedFiles := make([]PresignedFile, 0, len(normalized))
	skippedCount := 0

	if uploadTotal > 0 {
		s.quotaMu.Lock()
		defer s.quotaMu.Unlock()

		usage, _, err := s.getOrRefreshUsage(ctx, now)
		if err != nil {
			return nil, fmt.Errorf("check storage usage: %w", err)
		}
		reserved, err := s.store.ReservedBytes(ctx, now)
		if err != nil {
			return nil, fmt.Errorf("check reserved bytes: %w", err)
		}
		if usage.TotalBytes+reserved+uploadTotal > s.cfg.MaxStorageBytes {
			remaining := s.cfg.MaxStorageBytes - usage.TotalBytes - reserved
			if remaining < 0 {
				remaining = 0
			}
			return nil, &QuotaExceededError{
				Message: fmt.Sprintf("insufficient storage quota: need %d bytes, %d bytes remaining", uploadTotal, remaining),
			}
		}
	}

	for i, f := range normalized {
		if skipReasons[i] != "" {
			skippedCount++
			key := existingKeys[i]
			if key == "" {
				key = resolvedKeys[i]
			}
			presignedFiles = append(presignedFiles, PresignedFile{
				UploadID:   "",
				ObjectKey:  key,
				UploadMode: mode,
				Method:     "PUT",
				Headers:    map[string]string{},
				ExpiresAt:  now,
				Skipped:    true,
				SkipReason: skipReasons[i],
			})
			continue
		}

		uploadID := uuid.NewString()
		objectKey := resolvedKeys[i]

		var (
			uploadURL      string
			localUploadURL string
			method         = "PUT"
			headers        = map[string]string{"Content-Type": f.ContentType}
			expiresAt      = now.Add(s.cfg.PresignedURLTTL)
			lifecycle      string
		)
		if s.stagingMgr != nil {
			localUploadURL = fmt.Sprintf("/api/v1/uploads/batches/%s/items/%s/content", batchID, uploadID)
		}
		if mode == store.UploadModeLocal {
			lifecycle = store.LifecycleReceived
		} else {
			signed, err := s.objectStore.PresignPut(ctx, objectKey, f.ContentType, s.cfg.PresignedURLTTL)
			if err != nil {
				return nil, fmt.Errorf("presign upload: %w", err)
			}
			uploadURL = signed.URL
			method = signed.Method
			headers = signed.Headers
			expiresAt = signed.ExpiresAt
		}

		items = append(items, store.UploadItem{
			ID:                 uploadID,
			BatchID:            batchID,
			ObjectKey:          objectKey,
			OriginalFilename:   f.Filename,
			ContentType:        f.ContentType,
			DeclaredSize:       f.Size,
			Status:             store.ItemStatusPending,
			UploadMode:         mode,
			LifecycleState:     lifecycle,
			ThumbnailStatus:    store.ThumbnailStatusUnknown,
			LocalCleanupStatus: store.CleanupStatusNone,
			ExpiresAt:          expiresAt,
			CreatedAt:          now,
			UpdatedAt:          now,
		})
		presignedFiles = append(presignedFiles, PresignedFile{
			UploadID:       uploadID,
			ObjectKey:      objectKey,
			UploadMode:     mode,
			UploadURL:      uploadURL,
			LocalUploadURL: localUploadURL,
			Method:         method,
			Headers:        headers,
			ExpiresAt:      expiresAt,
		})
	}

	if len(items) == 0 {
		s.logger.Info("skipped duplicate upload batch",
			slog.String("upload_mode", mode),
			slog.Int("skipped_count", skippedCount),
		)
		return &CreateBatchResponse{
			BatchID:    "",
			UploadMode: mode,
			Files:      presignedFiles,
		}, nil
	}

	batch := store.UploadBatch{
		ID:        batchID,
		Status:    store.BatchStatusPending,
		CreatedAt: now,
		UpdatedAt: now,
		Items:     items,
	}
	if err := s.store.CreateUploadBatch(ctx, batch); err != nil {
		return nil, fmt.Errorf("persist upload batch: %w", err)
	}

	s.logger.Info("created upload batch",
		slog.String("batch_id", batchID),
		slog.String("upload_mode", mode),
		slog.Int("file_count", len(items)),
		slog.Int("skipped_count", skippedCount),
		slog.Int64("total_bytes", uploadTotal),
	)

	return &CreateBatchResponse{
		BatchID:    batchID,
		UploadMode: mode,
		Files:      presignedFiles,
	}, nil
}

// StageItemContent streams a raw uploaded photo body into local staging, validates
// exact size and media magic bytes, publishes it atomically for mergerfs/Immich,
// persists STAGED_LOCALLY in SQLite, and wakes the background recovery/upload worker.
func (s *Service) StageItemContent(
	ctx context.Context,
	batchID, uploadID string,
	r io.Reader,
	contentType string,
	contentLength int64,
) (*ItemStatusView, error) {
	if s.stagingMgr == nil {
		return nil, &ValidationError{Message: "local staging is not enabled"}
	}
	item, err := s.store.GetUploadItemByBatchAndID(ctx, batchID, uploadID)
	if err != nil {
		return nil, err
	}

	// Idempotent: if already staged locally or further along, return current status without overwriting.
	if item.UploadMode == store.UploadModeLocal && item.LifecycleState != "" &&
		item.LifecycleState != store.LifecycleReceived && item.LifecycleState != store.LifecycleStaging &&
		item.LifecycleState != store.LifecycleFailed {
		views := s.toItemViews([]store.UploadItem{*item})
		return &views[0], nil
	}
	if item.Status == store.ItemStatusCompleted {
		views := s.toItemViews([]store.UploadItem{*item})
		return &views[0], nil
	}
	if item.Status == store.ItemStatusDeleted || item.Status == store.ItemStatusExpired {
		return nil, &ValidationError{Message: fmt.Sprintf("upload item cannot be staged in status %q", item.Status)}
	}
	if contentLength > 0 && contentLength != item.DeclaredSize {
		return nil, &ValidationError{Message: fmt.Sprintf("content length %d does not match declared size %d", contentLength, item.DeclaredSize)}
	}
	if contentType != "" && normalizeMIME(contentType) != normalizeMIME(item.ContentType) && normalizeMIME(contentType) != "application/octet-stream" {
		return nil, &ValidationError{Message: fmt.Sprintf("content type %q does not match declared %q", contentType, item.ContentType)}
	}

	// Idempotent: if this object already exists in R2, do not stage or upload it again.
	if info, headErr := s.objectStore.HeadObject(ctx, item.ObjectKey); headErr == nil && info != nil {
		now := s.now()
		actual := info.Size
		item.ActualSize = &actual
		item.ETag = info.ETag
		item.Status = store.ItemStatusCompleted
		item.LifecycleState = store.LifecycleCompleted
		item.LocalCleanupStatus = store.CleanupStatusCompleted
		item.ThumbnailStatus = store.ThumbnailStatusUnknown
		item.R2VerifiedAt = &now
		item.ErrorMsg = ""
		item.LastErrorDetail = ""
		item.NextAttemptAt = nil
		item.UpdatedAt = now
		_ = s.store.UpdateUploadItemLifecycle(ctx, *item)
		_, _ = io.Copy(io.Discard, io.LimitReader(r, item.DeclaredSize+1))
		views := s.toItemViews([]store.UploadItem{*item})
		return &views[0], nil
	}

	now := s.now()
	item.UploadMode = store.UploadModeLocal
	item.LifecycleState = store.LifecycleStaging
	item.UpdatedAt = now
	if err := s.store.UpdateUploadItemLifecycle(ctx, *item); err != nil {
		return nil, fmt.Errorf("mark item staging: %w", err)
	}

	staged, err := s.stagingMgr.StageToTemp(
		ctx,
		s.objectStore.Prefix(),
		item.ObjectKey,
		r,
		item.DeclaredSize,
		item.ContentType,
		s.allowedMIME,
	)
	if err != nil {
		now = s.now()
		item.LastErrorDetail = err.Error()
		item.UpdatedAt = now
		switch {
		case errors.Is(err, staging.ErrCapacityExceeded):
			item.LifecycleState = store.LifecycleReceived
			_ = s.store.UpdateUploadItemLifecycle(ctx, *item)
			return nil, &CapacityError{Message: "local staging storage capacity exhausted; retry later"}
		case errors.Is(err, staging.ErrConcurrencyLimit):
			item.LifecycleState = store.LifecycleReceived
			_ = s.store.UpdateUploadItemLifecycle(ctx, *item)
			return nil, &ConcurrencyError{Message: "too many concurrent staged uploads; retry shortly"}
		case errors.Is(err, staging.ErrAlreadyExists):
			item.LifecycleState = store.LifecycleReceived
			_ = s.store.UpdateUploadItemLifecycle(ctx, *item)
			return nil, &ConflictError{Message: "staged file already exists for this object key"}
		case errors.Is(err, staging.ErrSizeMismatch), errors.Is(err, staging.ErrInvalidMedia), errors.Is(err, storage.ErrInvalidKey):
			item.LifecycleState = store.LifecycleFailed
			item.Status = store.ItemStatusFailed
			item.ErrorMsg = err.Error()
			_ = s.store.UpdateUploadItemLifecycle(ctx, *item)
			return nil, &ValidationError{Message: err.Error()}
		default:
			item.LifecycleState = store.LifecycleReceived
			_ = s.store.UpdateUploadItemLifecycle(ctx, *item)
			return nil, fmt.Errorf("stage upload content: %w", err)
		}
	}

	now = s.now()
	actual := staged.Size
	modUnix := staged.ModTime.UTC().Unix()
	item.UploadMode = store.UploadModeLocal
	item.LifecycleState = store.LifecycleStagedLocally
	item.LocalStagingPath = staged.StagingPath
	item.ChecksumSHA256 = staged.SHA256Hex
	item.ChecksumMD5 = staged.MD5Hex
	item.ActualSize = &actual
	item.ModTimeUnix = &modUnix
	item.StagedAt = &now
	item.LocalCleanupStatus = store.CleanupStatusPending
	item.ThumbnailStatus = store.ThumbnailStatusUnknown
	item.LastErrorDetail = ""
	item.ErrorMsg = ""
	item.NextAttemptAt = &now
	item.UpdatedAt = now
	if err := s.store.UpdateUploadItemLifecycle(ctx, *item); err != nil {
		// Preserve staged file so recovery can reconcile; do not delete blindly.
		return nil, fmt.Errorf("persist STAGED_LOCALLY state: %w", err)
	}

	s.logger.Info("upload staged locally",
		slog.String("batch_id", batchID),
		slog.String("upload_id", uploadID),
		slog.Int64("size_bytes", staged.Size),
		slog.Duration("staging_duration", staged.Duration),
	)

	s.InvalidateStagingCache()
	if s.pipeline != nil {
		s.pipeline.Wake()
	}

	views := s.toItemViews([]store.UploadItem{*item})
	return &views[0], nil
}

// GetStagingStats returns combined filesystem usage, SQLite lifecycle counts,
// and host/process memory telemetry for GET /api/v1/storage/staging.
func (s *Service) GetStagingStats(ctx context.Context) (*StagingStatusResponse, error) {
	var memSnap *sysstats.Snapshot
	if s.memStats != nil {
		snap := s.memStats.RecordAndSnapshot()
		memSnap = &snap
	}
	if s.stagingMgr == nil {
		return &StagingStatusResponse{
			Enabled: false,
			Staging: StagingStatsPayload{Healthy: false, UnhealthyReason: "local staging disabled"},
			Memory:  memSnap,
		}, nil
	}
	disk := s.stagingMgr.Stats(ctx)
	summary, err := s.store.CountLifecycleSummary(ctx)
	if err != nil {
		return nil, err
	}
	return &StagingStatusResponse{
		Enabled: true,
		Staging: StagingStatsPayload{
			UsedBytes:           disk.UsedBytes,
			MaxBytes:            disk.MaxBytes,
			FreeBytes:           disk.FreeBytes,
			MinFreeBytes:        disk.MinFreeBytes,
			PendingFiles:        summary.PendingFiles,
			ProcessingFiles:     summary.ProcessingFiles,
			CleanupPendingFiles: summary.CleanupPendingFiles,
			RetainedFiles:       summary.RetainedFiles,
			FailedFiles:         summary.FailedFiles,
			TempFiles:           disk.TempFileCount,
			Healthy:             disk.Healthy,
			UnhealthyReason:     disk.UnhealthyReason,
		},
		Memory: memSnap,
	}, nil
}

// GetBatch returns the current persisted status of an upload batch.
func (s *Service) GetBatch(ctx context.Context, batchID string) (*BatchStatusView, error) {
	batch, err := s.store.GetUploadBatch(ctx, batchID)
	if err != nil {
		return nil, err
	}
	return s.toBatchStatusView(batch), nil
}

// CompleteBatch idempotently verifies uploaded objects in R2 via HeadObject and ranged magic-byte
// reads, deletes invalid uploads, updates persisted status, invalidates usage cache, and
// schedules a debounced gallery sync when new files are verified.
func (s *Service) CompleteBatch(ctx context.Context, batchID string, uploadIDs []string) (*CompleteBatchResponse, error) {
	return s.CompleteBatchWithOptions(ctx, batchID, uploadIDs, false)
}

// CompleteBatchWithOptions behaves like CompleteBatch and, when deferGallerySync is true,
// persists verified keys for Immich album sync without triggering an Immich scan mid-upload.
func (s *Service) CompleteBatchWithOptions(ctx context.Context, batchID string, uploadIDs []string, deferGallerySync bool) (*CompleteBatchResponse, error) {
	batch, err := s.store.GetUploadBatch(ctx, batchID)
	if err != nil {
		return nil, err
	}
	if batch.Status == store.BatchStatusDeleted {
		return nil, &ValidationError{Message: "upload batch has been deleted"}
	}

	filter := make(map[string]struct{}, len(uploadIDs))
	for _, id := range uploadIDs {
		filter[id] = struct{}{}
	}

	type verifyResult struct {
		idx         int
		item        store.UploadItem
		newlyValid  bool
		stateChange bool
	}

	var toVerify []int
	for i, item := range batch.Items {
		if len(filter) > 0 {
			if _, wanted := filter[item.ID]; !wanted {
				continue
			}
		}
		if item.Status == store.ItemStatusPending || item.Status == store.ItemStatusExpired {
			// Skip local-mode items that are actively staged or managed by the local pipeline.
			if item.UploadMode == store.UploadModeLocal && item.LifecycleState != "" &&
				item.LifecycleState != store.LifecycleReceived {
				continue
			}
			toVerify = append(toVerify, i)
		}
	}

	results := make([]verifyResult, len(toVerify))
	sem := make(chan struct{}, verifyMaxConcurrency)
	var wg sync.WaitGroup

	for pos, itemIdx := range toVerify {
		wg.Add(1)
		go func(p, idx int, item store.UploadItem) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[p] = verifyResult{idx: idx, item: item}
				return
			}
			updated, newlyValid, changed := s.verifyItem(ctx, item)
			results[p] = verifyResult{
				idx:         idx,
				item:        updated,
				newlyValid:  newlyValid,
				stateChange: changed,
			}
		}(pos, itemIdx, batch.Items[itemIdx])
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var newlyVerifiedKeys []string
	for _, r := range results {
		if r.stateChange {
			if err := s.store.UpdateUploadItem(ctx, r.item); err != nil {
				return nil, fmt.Errorf("update upload item %s: %w", r.item.ID, err)
			}
			batch.Items[r.idx] = r.item
		}
		if r.newlyValid {
			newlyVerifiedKeys = append(newlyVerifiedKeys, r.item.ObjectKey)
		}
	}

	var completedCount, failedCount, pendingCount int
	for _, item := range batch.Items {
		switch item.Status {
		case store.ItemStatusCompleted:
			completedCount++
		case store.ItemStatusFailed, store.ItemStatusExpired, store.ItemStatusDeleted:
			failedCount++
		default:
			pendingCount++
		}
	}

	now := s.now()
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

	if newStatus != batch.Status || len(newlyVerifiedKeys) > 0 {
		if err := s.store.UpdateUploadBatchStatus(ctx, batch.ID, newStatus, now, completedAt); err != nil {
			return nil, fmt.Errorf("update batch status: %w", err)
		}
		batch.Status = newStatus
		batch.UpdatedAt = now
		batch.CompletedAt = completedAt
	}

	resp := &CompleteBatchResponse{
		BatchID:        batch.ID,
		Status:         batch.Status,
		CompletedCount: completedCount,
		FailedCount:    failedCount,
		PendingCount:   pendingCount,
		Items:          s.toItemViews(batch.Items),
	}

	if len(newlyVerifiedKeys) > 0 {
		s.InvalidateUsageCache()
	}
	_ = deferGallerySync

	s.logger.Info("processed upload batch completion",
		slog.String("batch_id", batch.ID),
		slog.String("status", batch.Status),
		slog.Int("completed", completedCount),
		slog.Int("failed", failedCount),
		slog.Int("pending", pendingCount),
		slog.Int("newly_verified", len(newlyVerifiedKeys)),
	)

	return resp, nil
}

func (s *Service) verifyItem(ctx context.Context, item store.UploadItem) (store.UploadItem, bool, bool) {
	now := s.now()
	info, err := s.objectStore.HeadObject(ctx, item.ObjectKey)
	if errors.Is(err, storage.ErrNotFound) {
		item.UpdatedAt = now
		if now.After(item.ExpiresAt) {
			item.Status = store.ItemStatusExpired
			item.ErrorMsg = "upload expired before object was received"
			return item, false, true
		}
		item.ErrorMsg = "object not found in storage"
		return item, false, true
	}
	if err != nil {
		item.UpdatedAt = now
		item.ErrorMsg = "transient verification error"
		s.logger.Warn("head object failed during upload verification",
			slog.String("upload_id", item.ID),
			slog.String("error", err.Error()),
		)
		return item, false, true
	}

	reject := func(reason string) (store.UploadItem, bool, bool) {
		if delErr := s.objectStore.DeleteObject(ctx, item.ObjectKey); delErr != nil {
			s.logger.Warn("failed to delete invalid uploaded object",
				slog.String("upload_id", item.ID),
				slog.String("error", delErr.Error()),
			)
		}
		actual := info.Size
		item.ActualSize = &actual
		item.ETag = info.ETag
		item.Status = store.ItemStatusFailed
		item.ErrorMsg = reason
		item.UpdatedAt = now
		return item, false, true
	}

	if info.Size <= 0 {
		return reject("uploaded object is empty")
	}
	if info.Size > s.cfg.MaxUploadSizeBytes {
		return reject("uploaded object exceeds maximum allowed size")
	}
	if info.Size != item.DeclaredSize {
		return reject(fmt.Sprintf("uploaded size %d does not match declared size %d", info.Size, item.DeclaredSize))
	}
	if info.ContentType != "" && normalizeMIME(info.ContentType) != normalizeMIME(item.ContentType) {
		return reject(fmt.Sprintf("uploaded content type %q does not match declared %q", info.ContentType, item.ContentType))
	}

	headBytes, err := s.objectStore.GetObjectRange(ctx, item.ObjectKey, 0, magicByteRangeEnd)
	if err != nil {
		item.UpdatedAt = now
		item.ErrorMsg = "failed to inspect uploaded image signature"
		s.logger.Warn("ranged read failed during upload verification",
			slog.String("upload_id", item.ID),
			slog.String("error", err.Error()),
		)
		return item, false, true
	}
	if err := storage.ValidateMagicBytes(item.ContentType, headBytes); err != nil {
		// Mobile/chat apps frequently save valid WebP/PNG/HEIC/AVIF/GIF images with a
		// .jpg extension reported as image/jpeg. Accept when the actual bytes match an
		// allowed MIME type in the same media family; reject and delete anything else.
		declaredMIME := normalizeMIME(item.ContentType)
		detectedMIME := storage.DetectMediaMIME(headBytes)
		if detectedMIME != "" && sameMediaFamily(declaredMIME, detectedMIME) {
			if _, allowed := s.allowedMIME[detectedMIME]; allowed {
				s.logger.Warn("upload content type mismatched media signature; accepting allowed format",
					slog.String("upload_id", item.ID),
					slog.String("declared_mime", declaredMIME),
					slog.String("detected_mime", detectedMIME),
				)
			} else {
				logLen := len(headBytes)
				if logLen > 12 {
					logLen = 12
				}
				s.logger.Warn("upload rejected due to disallowed detected media signature",
					slog.String("upload_id", item.ID),
					slog.String("declared_mime", declaredMIME),
					slog.String("detected_mime", detectedMIME),
					slog.String("head_hex", hex.EncodeToString(headBytes[:logLen])),
				)
				return reject(err.Error())
			}
		} else {
			logLen := len(headBytes)
			if logLen > 12 {
				logLen = 12
			}
			s.logger.Warn("upload rejected due to invalid media signature",
				slog.String("upload_id", item.ID),
				slog.String("declared_mime", declaredMIME),
				slog.String("detected_mime", detectedMIME),
				slog.String("head_hex", hex.EncodeToString(headBytes[:logLen])),
			)
			return reject(err.Error())
		}
	}

	actual := info.Size
	item.ActualSize = &actual
	item.ETag = info.ETag
	item.Status = store.ItemStatusCompleted
	item.ErrorMsg = ""
	item.UpdatedAt = now
	return item, true, true
}

// DeleteBatch cancels a batch by deleting any unverified pending objects from storage
// and marking pending items deleted. Already completed photos are preserved and must be
// deleted through the photo deletion endpoint.
func (s *Service) DeleteBatch(ctx context.Context, batchID string) error {
	batch, err := s.store.GetUploadBatch(ctx, batchID)
	if err != nil {
		return err
	}
	now := s.now()
	for _, item := range batch.Items {
		if item.Status == store.ItemStatusCompleted || item.Status == store.ItemStatusDeleted {
			continue
		}
		if delErr := s.objectStore.DeleteObject(ctx, item.ObjectKey); delErr != nil && !errors.Is(delErr, storage.ErrNotFound) {
			s.logger.Warn("failed to remove pending object on batch delete",
				slog.String("batch_id", batchID),
				slog.String("upload_id", item.ID),
				slog.String("error", delErr.Error()),
			)
		}
		item.Status = store.ItemStatusDeleted
		item.ErrorMsg = "batch cancelled"
		item.UpdatedAt = now
		if err := s.store.UpdateUploadItem(ctx, item); err != nil {
			return fmt.Errorf("mark item %s deleted: %w", item.ID, err)
		}
	}
	return s.store.UpdateUploadBatchStatus(ctx, batchID, store.BatchStatusDeleted, now, nil)
}

// ReconcileExpired marks expired pending upload items whose objects never arrived in storage,
// freeing their reserved storage quota.
func (s *Service) ReconcileExpired(ctx context.Context) (int, error) {
	now := s.now()
	items, err := s.store.ListExpiredPendingItems(ctx, now, 100)
	if err != nil {
		return 0, err
	}
	reconciled := 0
	for _, item := range items {
		_, headErr := s.objectStore.HeadObject(ctx, item.ObjectKey)
		if errors.Is(headErr, storage.ErrNotFound) {
			item.Status = store.ItemStatusExpired
			item.ErrorMsg = "upload expired without object"
			item.UpdatedAt = now
			if err := s.store.UpdateUploadItem(ctx, item); err == nil {
				reconciled++
			}
		} else if headErr == nil {
			// Object exists; do not delete automatically—mark failed/pending notice for manual completion.
			s.logger.Info("expired pending upload exists in storage awaiting completion verification",
				slog.String("batch_id", item.BatchID),
				slog.String("upload_id", item.ID),
			)
		}
	}
	return reconciled, nil
}

// RefreshBatch issues fresh presigned PUT URLs for pending or expired items in an existing batch.
// Completed, failed, and deleted items are skipped.
func (s *Service) RefreshBatch(ctx context.Context, batchID string, uploadIDs []string) (*RefreshBatchResponse, error) {
	batch, err := s.store.GetUploadBatch(ctx, batchID)
	if err != nil {
		return nil, err
	}
	if batch.Status == store.BatchStatusDeleted {
		return nil, &ValidationError{Message: "upload batch has been deleted"}
	}

	filter := make(map[string]struct{}, len(uploadIDs))
	for _, id := range uploadIDs {
		filter[id] = struct{}{}
	}

	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()

	now := s.now()
	var targets []store.UploadItem
	var additionalBytes int64
	for _, item := range batch.Items {
		if len(filter) > 0 {
			if _, wanted := filter[item.ID]; !wanted {
				continue
			}
		}
		if item.Status != store.ItemStatusPending && item.Status != store.ItemStatusExpired {
			continue
		}
		targets = append(targets, item)
		if item.Status == store.ItemStatusExpired || !item.ExpiresAt.After(now) {
			additionalBytes += item.DeclaredSize
		}
	}

	if len(targets) == 0 {
		return nil, &ValidationError{Message: "no pending or expired items eligible for refresh"}
	}

	if additionalBytes > 0 {
		usage, _, err := s.getOrRefreshUsage(ctx, now)
		if err != nil {
			return nil, fmt.Errorf("check storage usage: %w", err)
		}
		reserved, err := s.store.ReservedBytes(ctx, now)
		if err != nil {
			return nil, fmt.Errorf("check reserved bytes: %w", err)
		}
		if usage.TotalBytes+reserved+additionalBytes > s.cfg.MaxStorageBytes {
			remaining := s.cfg.MaxStorageBytes - usage.TotalBytes - reserved
			if remaining < 0 {
				remaining = 0
			}
			return nil, &QuotaExceededError{
				Message: fmt.Sprintf("insufficient storage quota: need %d bytes, %d bytes remaining", additionalBytes, remaining),
			}
		}
	}

	files := make([]PresignedFile, 0, len(targets))
	for _, item := range targets {
		signed, err := s.objectStore.PresignPut(ctx, item.ObjectKey, item.ContentType, s.cfg.PresignedURLTTL)
		if err != nil {
			return nil, fmt.Errorf("presign upload refresh: %w", err)
		}
		if err := s.store.UpdateUploadItemRefresh(ctx, item.ID, signed.ExpiresAt, now); err != nil {
			return nil, fmt.Errorf("update refreshed upload item %s: %w", item.ID, err)
		}
		files = append(files, PresignedFile{
			UploadID:  item.ID,
			ObjectKey: item.ObjectKey,
			UploadURL: signed.URL,
			Method:    signed.Method,
			Headers:   signed.Headers,
			ExpiresAt: signed.ExpiresAt,
		})
	}

	if batch.Status == store.BatchStatusFailed || batch.Status == store.BatchStatusCompleted {
		_ = s.store.UpdateUploadBatchStatus(ctx, batch.ID, store.BatchStatusPending, now, nil)
	}

	s.logger.Info("refreshed presigned upload URLs",
		slog.String("batch_id", batchID),
		slog.Int("file_count", len(files)),
	)

	return &RefreshBatchResponse{
		BatchID: batchID,
		Files:   files,
	}, nil
}

// GetUsage returns cached storage statistics, pending reservations, and quota headroom.
func (s *Service) GetUsage(ctx context.Context, forceRefresh bool) (*UsageReport, error) {
	now := s.now()
	if forceRefresh {
		s.InvalidateUsageCache()
	}
	stats, cachedAt, err := s.getOrRefreshUsage(ctx, now)
	if err != nil {
		return nil, err
	}
	reserved, err := s.store.ReservedBytes(ctx, now)
	if err != nil {
		return nil, err
	}
	pendingCount, err := s.store.CountPendingItems(ctx, now)
	if err != nil {
		return nil, err
	}
	remaining := s.cfg.MaxStorageBytes - stats.TotalBytes - reserved
	if remaining < 0 {
		remaining = 0
	}
	return &UsageReport{
		TotalBytes:         stats.TotalBytes,
		ObjectCount:        stats.ObjectCount,
		QuotaBytes:         s.cfg.MaxStorageBytes,
		RemainingBytes:     remaining,
		ReservedBytes:      reserved,
		PendingUploadCount: pendingCount,
		CachedAt:           cachedAt,
	}, nil
}

// InvalidateUsageCache clears cached storage statistics so the next lookup refreshes from R2.
func (s *Service) InvalidateUsageCache() {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.cachedUsage = nil
	s.cachedAt = time.Time{}
}

func (s *Service) getOrRefreshUsage(ctx context.Context, now time.Time) (*storage.UsageStats, time.Time, error) {
	s.cacheMu.Lock()
	if s.cachedUsage != nil && now.Sub(s.cachedAt) < s.cfg.UsageCacheTTL {
		cp := *s.cachedUsage
		at := s.cachedAt
		s.cacheMu.Unlock()
		return &cp, at, nil
	}
	s.cacheMu.Unlock()

	stats, err := s.objectStore.CalculateUsage(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}

	s.cacheMu.Lock()
	s.cachedUsage = stats
	s.cachedAt = now
	cp := *stats
	s.cacheMu.Unlock()
	return &cp, now, nil
}

func (s *Service) toBatchStatusView(batch *store.UploadBatch) *BatchStatusView {
	return &BatchStatusView{
		BatchID:     batch.ID,
		Status:      batch.Status,
		CreatedAt:   batch.CreatedAt,
		UpdatedAt:   batch.UpdatedAt,
		CompletedAt: batch.CompletedAt,
		Items:       s.toItemViews(batch.Items),
	}
}

func (s *Service) toItemViews(items []store.UploadItem) []ItemStatusView {
	views := make([]ItemStatusView, 0, len(items))
	for _, item := range items {
		errMsg := item.ErrorMsg
		if errMsg == "" && item.LastErrorDetail != "" {
			errMsg = item.LastErrorDetail
		}
		v := ItemStatusView{
			UploadID:           item.ID,
			ObjectKey:          item.ObjectKey,
			OriginalFilename:   item.OriginalFilename,
			ContentType:        item.ContentType,
			DeclaredSize:       item.DeclaredSize,
			ActualSize:         item.ActualSize,
			Status:             item.Status,
			UploadMode:         item.UploadMode,
			LifecycleState:     item.LifecycleState,
			LocalStagingStatus: deriveLocalStagingStatus(item),
			R2UploadStatus:     deriveR2UploadStatus(item),
			ImmichSyncStatus:   deriveImmichSyncStatus(item),
			ThumbnailStatus:    item.ThumbnailStatus,
			LocalCleanupStatus: item.LocalCleanupStatus,
			ImmichAssetID:      item.ImmichAssetID,
			ChecksumSHA256:     item.ChecksumSHA256,
			RetryCount:         item.RetryCount,
			CleanupEligibleAt:  item.CleanupEligibleAt,
			Error:              errMsg,
			ExpiresAt:          item.ExpiresAt,
			UpdatedAt:          item.UpdatedAt,
		}
		if item.Status == store.ItemStatusCompleted {
			if photoID, err := storage.EncodePhotoID(s.objectStore.Prefix(), item.ObjectKey); err == nil {
				v.PhotoID = photoID
			}
		}
		views = append(views, v)
	}
	return views
}

func deriveLocalStagingStatus(item store.UploadItem) string {
	if item.UploadMode != store.UploadModeLocal {
		return "skipped"
	}
	switch item.LifecycleState {
	case store.LifecycleReceived:
		return "pending"
	case store.LifecycleStaging:
		return "staging"
	case store.LifecycleFailed:
		if item.StagedAt != nil {
			return "staged"
		}
		return "failed"
	case store.LifecycleCompleted:
		if item.CleanedUpAt != nil || item.LocalCleanupStatus == store.CleanupStatusCompleted {
			return "cleaned"
		}
		return "staged"
	default:
		if item.CleanedUpAt != nil {
			return "cleaned"
		}
		if item.StagedAt != nil {
			return "staged"
		}
		return "pending"
	}
}

func deriveR2UploadStatus(item store.UploadItem) string {
	if item.UploadMode != store.UploadModeLocal {
		switch item.Status {
		case store.ItemStatusCompleted:
			return "verified"
		case store.ItemStatusFailed:
			return "failed"
		case store.ItemStatusExpired:
			return "expired"
		default:
			return "pending"
		}
	}
	switch item.LifecycleState {
	case store.LifecycleReceived, store.LifecycleStaging, store.LifecycleStagedLocally:
		return "pending"
	case store.LifecycleUploadingToR2:
		return "uploading"
	case store.LifecycleUploadedToR2:
		return "uploaded"
	case store.LifecycleFailed:
		if item.R2VerifiedAt != nil {
			return "verified"
		}
		return "failed"
	default:
		return "verified"
	}
}

func deriveImmichSyncStatus(item store.UploadItem) string {
	if item.UploadMode != store.UploadModeLocal {
		if item.Status == store.ItemStatusCompleted {
			return "manual"
		}
		return "pending"
	}
	switch item.LifecycleState {
	case store.LifecycleCacheRefreshed:
		return "cache_refreshed"
	case store.LifecycleImmichScanQueued:
		return "scan_queued"
	case store.LifecycleImmichProcessing:
		return "processing"
	case store.LifecycleImmichProcessingCompleted, store.LifecycleLocalCleanupPending:
		return "completed"
	case store.LifecycleCompleted:
		if item.ImmichProcessedAt != nil {
			return "completed"
		}
		return "manual"
	case store.LifecycleFailed:
		return "failed"
	default:
		return "pending"
	}
}

func normalizeMIME(raw string) string {
	mt, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(raw))
	}
	return strings.ToLower(strings.TrimSpace(mt))
}

func sameMediaFamily(a, b string) bool {
	famA, _, okA := strings.Cut(a, "/")
	famB, _, okB := strings.Cut(b, "/")
	return okA && okB && famA != "" && famA == famB
}

// listExistingKeysForFolders loads existing R2 object keys for each unique target
// folder using paginated delimiter-scoped ListPrefix calls (1 API call per 1,000
// objects instead of 1 WAN HeadObject per file). Returns nil if the store does not
// implement PrefixLister or if listing failed (callers then fall back to HeadObject).
func (s *Service) listExistingKeysForFolders(ctx context.Context, relFolders map[string]struct{}) map[string]string {
	lister, ok := s.objectStore.(storage.PrefixLister)
	if !ok || len(relFolders) == 0 {
		return nil
	}
	const maxPagesPerFolder = 20
	existing := make(map[string]string)
	for relDir := range relFolders {
		cursor := ""
		for pageNum := 0; pageNum < maxPagesPerFolder; pageNum++ {
			if ctx.Err() != nil {
				return nil
			}
			page, err := lister.ListPrefix(ctx, relDir, cursor, 1000, true)
			if err != nil {
				if ctx.Err() == nil {
					s.logger.Warn("duplicate check ListPrefix failed; falling back to HeadObject",
						slog.String("folder", relDir),
						slog.String("error", err.Error()),
					)
				}
				return nil
			}
			for _, obj := range page.Objects {
				existing[obj.Key] = obj.Key
				if idx := strings.LastIndexByte(obj.Key, '/'); idx >= 0 {
					dirPrefix := obj.Key[:idx+1]
					base := obj.Key[idx+1:]
					if origName, hasUUID := stripLeadingUUIDPrefix(base); hasUUID {
						canonical := dirPrefix + origName
						if _, exists := existing[canonical]; !exists {
							existing[canonical] = obj.Key
						}
					}
				} else if origName, hasUUID := stripLeadingUUIDPrefix(obj.Key); hasUUID {
					if _, exists := existing[origName]; !exists {
						existing[origName] = obj.Key
					}
				}
			}
			if !page.IsTruncated || page.NextContinuationToken == "" {
				break
			}
			cursor = page.NextContinuationToken
		}
	}
	return existing
}

// stripLeadingUUIDPrefix detects legacy "<uuid>-<filename>" object names and returns
// the stripped "<filename>" so duplicate checks also match pre-existing R2 objects.
func stripLeadingUUIDPrefix(name string) (string, bool) {
	if len(name) <= 37 || name[36] != '-' {
		return "", false
	}
	prefix := name[:36]
	if _, err := uuid.Parse(prefix); err != nil {
		return "", false
	}
	return name[37:], true
}
