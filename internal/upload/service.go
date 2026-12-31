// Package upload implements the direct-to-R2 presigned upload batch lifecycle,
// server-side verification (HeadObject + ranged magic-byte checks), quota
// enforcement, and cached storage usage statistics.
package upload

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"photo-vault/internal/storage"
	"photo-vault/internal/store"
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

// QuotaExceededError indicates the upload batch would exceed MAX_STORAGE_GB (HTTP 403/507/409).
type QuotaExceededError struct {
	Message string
}

func (e *QuotaExceededError) Error() string { return e.Message }

// GalleryScheduler is implemented by gallery.Worker.
type GalleryScheduler interface {
	RequestSync(ctx context.Context, reason string, affectedKeys []string) error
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

// PresignedFile describes the presigned upload details returned to the client.
type PresignedFile struct {
	UploadID  string            `json:"uploadId"`
	ObjectKey string            `json:"objectKey"`
	UploadURL string            `json:"uploadUrl"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expiresAt"`
}

// CreateBatchResponse is returned by POST /api/v1/uploads/batches.
type CreateBatchResponse struct {
	BatchID string          `json:"batchId"`
	Files   []PresignedFile `json:"files"`
}

// ItemStatusView represents a single upload item's persisted state.
type ItemStatusView struct {
	UploadID         string    `json:"uploadId"`
	ObjectKey        string    `json:"objectKey"`
	PhotoID          string    `json:"photoId,omitempty"`
	OriginalFilename string    `json:"originalFilename"`
	ContentType      string    `json:"contentType"`
	DeclaredSize     int64     `json:"declaredSize"`
	ActualSize       *int64    `json:"actualSize,omitempty"`
	Status           string    `json:"status"`
	Error            string    `json:"error,omitempty"`
	ExpiresAt        time.Time `json:"expiresAt"`
	UpdatedAt        time.Time `json:"updatedAt"`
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
	store       *store.Store
	objectStore storage.Store
	gallery     GalleryScheduler
	logger      *slog.Logger
	cfg         Config
	allowedMIME map[string]struct{}
	now         func() time.Time

	quotaMu sync.Mutex

	cacheMu     sync.Mutex
	cachedUsage *storage.UsageStats
	cachedAt    time.Time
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

// Policy returns a copy of the upload policy configuration.
func (s *Service) Policy() Config {
	mimes := make([]string, len(s.cfg.AllowedMIMETypes))
	copy(mimes, s.cfg.AllowedMIMETypes)
	cp := s.cfg
	cp.AllowedMIMETypes = mimes
	return cp
}

// CreateBatch validates upload requests, reserves storage quota, generates unique keys
// and presigned PUT URLs, and persists the batch atomically.
func (s *Service) CreateBatch(ctx context.Context, files []CreateFileRequest) (*CreateBatchResponse, error) {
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

	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()

	now := s.now()
	usage, _, err := s.getOrRefreshUsage(ctx, now)
	if err != nil {
		return nil, fmt.Errorf("check storage usage: %w", err)
	}
	reserved, err := s.store.ReservedBytes(ctx, now)
	if err != nil {
		return nil, fmt.Errorf("check reserved bytes: %w", err)
	}
	if usage.TotalBytes+reserved+batchTotal > s.cfg.MaxStorageBytes {
		remaining := s.cfg.MaxStorageBytes - usage.TotalBytes - reserved
		if remaining < 0 {
			remaining = 0
		}
		return nil, &QuotaExceededError{
			Message: fmt.Sprintf("insufficient storage quota: need %d bytes, %d bytes remaining", batchTotal, remaining),
		}
	}

	batchID := uuid.NewString()
	items := make([]store.UploadItem, 0, len(normalized))
	presignedFiles := make([]PresignedFile, 0, len(normalized))

	for _, f := range normalized {
		uploadID := uuid.NewString()
		objectKey, err := storage.GenerateObjectKeyInFolder(s.objectStore.Prefix(), f.Folder, f.Filename, f.ContentType, now)
		if err != nil {
			return nil, fmt.Errorf("generate object key: %w", err)
		}
		signed, err := s.objectStore.PresignPut(ctx, objectKey, f.ContentType, s.cfg.PresignedURLTTL)
		if err != nil {
			return nil, fmt.Errorf("presign upload: %w", err)
		}
		expiresAt := signed.ExpiresAt
		items = append(items, store.UploadItem{
			ID:               uploadID,
			BatchID:          batchID,
			ObjectKey:        objectKey,
			OriginalFilename: f.Filename,
			ContentType:      f.ContentType,
			DeclaredSize:     f.Size,
			Status:           store.ItemStatusPending,
			ExpiresAt:        expiresAt,
			CreatedAt:        now,
			UpdatedAt:        now,
		})
		presignedFiles = append(presignedFiles, PresignedFile{
			UploadID:  uploadID,
			ObjectKey: objectKey,
			UploadURL: signed.URL,
			Method:    signed.Method,
			Headers:   signed.Headers,
			ExpiresAt: expiresAt,
		})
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
		slog.Int("file_count", len(items)),
		slog.Int64("total_bytes", batchTotal),
	)

	return &CreateBatchResponse{
		BatchID: batchID,
		Files:   presignedFiles,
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
		if s.gallery != nil {
			if err := s.gallery.RequestSync(ctx, "upload", newlyVerifiedKeys); err != nil {
				resp.GallerySyncError = "failed to schedule gallery refresh"
				s.logger.Error("failed to schedule gallery sync after upload",
					slog.String("batch_id", batch.ID),
					slog.String("error", err.Error()),
				)
			} else {
				resp.GallerySyncScheduled = true
			}
		}
	}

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
		v := ItemStatusView{
			UploadID:         item.ID,
			ObjectKey:        item.ObjectKey,
			OriginalFilename: item.OriginalFilename,
			ContentType:      item.ContentType,
			DeclaredSize:     item.DeclaredSize,
			ActualSize:       item.ActualSize,
			Status:           item.Status,
			Error:            item.ErrorMsg,
			ExpiresAt:        item.ExpiresAt,
			UpdatedAt:        item.UpdatedAt,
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
