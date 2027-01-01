package upload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"photo-vault/internal/gallery"
	"photo-vault/internal/staging"
	"photo-vault/internal/storage"
	"photo-vault/internal/store"
)

type localMemStorage struct {
	*memStorage
	putErr  error
	headErr error
	putFn   func(key string, data []byte, sha256Hex string) (string, map[string]string)
}

func (l *localMemStorage) PutFile(_ context.Context, key, filePath, contentType string, size int64, sha256Hex string) (*storage.PutFileResult, error) {
	if l.putErr != nil {
		return nil, l.putErr
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	etag := "0123456789abcdef0123456789abcdef-2" // simulate multipart ETag (not MD5!)
	meta := map[string]string{"sha256": sha256Hex}
	if l.putFn != nil {
		etag, meta = l.putFn(key, data, sha256Hex)
	}
	l.mu.Lock()
	l.objects[key] = memObject{
		data:        data,
		contentType: contentType,
		etag:        etag,
		modTime:     time.Now().UTC(),
	}
	l.mu.Unlock()
	_ = meta
	return &storage.PutFileResult{ETag: etag, Size: int64(len(data))}, nil
}

func (l *localMemStorage) HeadObject(ctx context.Context, key string) (*storage.ObjectInfo, error) {
	if l.headErr != nil {
		return nil, l.headErr
	}
	info, err := l.memStorage.HeadObject(ctx, key)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	obj := l.objects[key]
	l.mu.Unlock()
	sum := sha256.Sum256(obj.data)
	info.Metadata = map[string]string{"sha256": hex.EncodeToString(sum[:])}
	return info, nil
}

type fakeMounts struct {
	mu           sync.Mutex
	rcloneMount  string
	mergerFSMnt  string
	checkErr     error
	refreshErr   error
	mergerFSErr  error
	refreshCalls int
}

func (f *fakeMounts) CheckAvailable(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checkErr
}

func (f *fakeMounts) Refresh(_ context.Context, _ []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshCalls++
	return f.refreshErr
}

func (f *fakeMounts) CheckMergerFSHealth(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mergerFSErr
}

func (f *fakeMounts) ConfirmObjectReadable(_ context.Context, mountRoot, objectKey string, expectedSize int64) (os.FileInfo, error) {
	full := filepath.Join(mountRoot, filepath.FromSlash(objectKey))
	fi, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if expectedSize > 0 && fi.Size() != expectedSize {
		return nil, errors.New("size mismatch on mount")
	}
	return fi, nil
}

func (f *fakeMounts) MountPath() string    { return f.rcloneMount }
func (f *fakeMounts) MergerFSPath() string { return f.mergerFSMnt }

type fakeImmichInspector struct {
	mu           sync.Mutex
	asset        *gallery.AssetDetail
	thumbOK      bool
	thumbSupport bool
	prevOK       bool
	prevSupport  bool
}

func (f *fakeImmichInspector) FindAssetByObjectKey(_ context.Context, _, _ string) (*gallery.AssetDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asset == nil {
		return nil, nil
	}
	cp := *f.asset
	return &cp, nil
}

func (f *fakeImmichInspector) GetAsset(_ context.Context, _ string) (*gallery.AssetDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asset == nil {
		return nil, nil
	}
	cp := *f.asset
	return &cp, nil
}

func (f *fakeImmichInspector) CheckThumbnailAvailable(_ context.Context, _, size string) (bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if size == "preview" {
		return f.prevOK, f.prevSupport, nil
	}
	return f.thumbOK, f.thumbSupport, nil
}

type noopScheduler struct {
	mu    sync.Mutex
	calls int
	err   error
	keys  []string
}

func (n *noopScheduler) RequestSync(_ context.Context, _ string, keys []string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls++
	if n.err != nil {
		return n.err
	}
	n.keys = append(n.keys, keys...)
	return nil
}

func setupLocalEnv(t *testing.T) (*store.Store, *Service, *LocalPipeline, *localMemStorage, *staging.Manager, *fakeMounts, *fakeImmichInspector, *noopScheduler, string, string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	root := t.TempDir()
	stageDir := filepath.Join(root, "staging")
	tempDir := filepath.Join(root, "tmp")
	rcloneDir := filepath.Join(root, "rclone")
	unionDir := filepath.Join(root, "union")
	for _, d := range []string{stageDir, tempDir, rcloneDir, unionDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	obj := &localMemStorage{memStorage: newMemStorage("")}
	gal := &noopScheduler{}
	mgr, err := staging.NewManager(staging.Config{
		StagingPath:      stageDir,
		TempPath:         tempDir,
		MaxSizeBytes:     50 * 1024 * 1024,
		MinFreeBytes:     0,
		MaxFileSizeBytes: 50 * 1024 * 1024,
		MaxConcurrent:    2,
		Logger:           logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	mounts := &fakeMounts{rcloneMount: rcloneDir, mergerFSMnt: unionDir}
	immich := &fakeImmichInspector{thumbSupport: true, prevSupport: true}

	svc := NewService(st, obj, gal, logger, Config{
		MaxUploadSizeBytes: 50 * 1024 * 1024,
		MaxBatchSize:       10,
		MaxStorageBytes:    100 * 1024 * 1024,
		PresignedURLTTL:    10 * time.Minute,
		AllowedMIMETypes:   []string{"image/jpeg", "image/png"},
	})
	pipe := NewLocalPipeline(st, obj, mgr, mounts, immich, gal, svc.InvalidateUsageCache, logger, PipelineConfig{
		ExternalLibraryPath: "/external/photos",
		PollInterval:        time.Second,
		ProcessingTimeout:   5 * time.Second,
		CleanupInterval:     time.Minute,
		CleanupGracePeriod:  0,
		Concurrency:         2,
		BaseRetry:           time.Millisecond,
		MaxRetry:            time.Millisecond * 10,
		MaxR2Retries:        2,
	})
	svc.SetLocalStaging(mgr, pipe)
	return st, svc, pipe, obj, mgr, mounts, immich, gal, rcloneDir, unionDir
}

func makeJPEG(n int) []byte {
	b := make([]byte, n)
	copy(b, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'})
	return b
}

func TestLocalPipelineFullHappyPath(t *testing.T) {
	ctx := context.Background()
	st, svc, pipe, obj, mgr, mounts, immich, gal, rcloneDir, unionDir := setupLocalEnv(t)

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	pipe.SetClock(func() time.Time { return now })
	svc.SetClock(func() time.Time { return now })

	data := makeJPEG(2048)
	batch, err := svc.CreateBatchWithMode(ctx, []CreateFileRequest{
		{Filename: "IMG_001.jpg", ContentType: "image/jpeg", Size: int64(len(data))},
	}, store.UploadModeLocal)
	if err != nil {
		t.Fatalf("CreateBatchWithMode failed: %v", err)
	}
	f := batch.Files[0]
	if f.LocalUploadURL == "" {
		t.Fatalf("expected LocalUploadURL for local upload mode")
	}

	view, err := svc.StageItemContent(ctx, batch.BatchID, f.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data)))
	if err != nil {
		t.Fatalf("StageItemContent failed: %v", err)
	}
	if view.LifecycleState != store.LifecycleStagedLocally {
		t.Fatalf("expected STAGED_LOCALLY, got %s", view.LifecycleState)
	}

	// Duplicate StageItemContent is idempotent.
	dupView, err := svc.StageItemContent(ctx, batch.BatchID, f.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data)))
	if err != nil || dupView.LifecycleState != store.LifecycleStagedLocally {
		t.Fatalf("expected idempotent StageItemContent response, got %v, %v", dupView, err)
	}

	// Populate fake rclone and union mount files so mount confirmation succeeds.
	for _, mnt := range []string{rcloneDir, unionDir} {
		dst := filepath.Join(mnt, filepath.FromSlash(f.ObjectKey))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Tick 1: STAGED_LOCALLY -> UPLOADING_TO_R2 -> UPLOADED_TO_R2 -> R2_VERIFIED (multipart ETag allowed!)
	pipe.RunOnce(ctx)
	item, _ := st.GetUploadItem(ctx, f.UploadID)
	if item.LifecycleState != store.LifecycleR2Verified {
		t.Fatalf("expected R2_VERIFIED, got %s (err=%s)", item.LifecycleState, item.LastErrorDetail)
	}
	if item.Status != store.ItemStatusCompleted {
		t.Fatalf("expected ItemStatusCompleted once R2 verified, got %s", item.Status)
	}

	// Tick 2: R2_VERIFIED -> CACHE_REFRESHED -> IMMICH_SCAN_QUEUED
	pipe.RunOnce(ctx)
	item, _ = st.GetUploadItem(ctx, f.UploadID)
	if item.LifecycleState != store.LifecycleImmichScanQueued {
		t.Fatalf("expected IMMICH_SCAN_QUEUED, got %s (err=%s)", item.LifecycleState, item.LastErrorDetail)
	}
	if gal.calls != 1 || mounts.refreshCalls != 1 {
		t.Fatalf("expected 1 scan & 1 targeted refresh, got scan=%d refresh=%d", gal.calls, mounts.refreshCalls)
	}

	// Simulate Immich asset discovery & completed metadata/thumbnails/previews.
	immich.asset = &gallery.AssetDetail{
		ID:               "immich-asset-123",
		OriginalFileName: filepath.Base(f.ObjectKey),
		OriginalPath:     "/external/photos/" + f.ObjectKey,
		HasMetadata:      true,
		Thumbhash:        "abc123thumbhash",
	}
	immich.thumbOK = true
	immich.prevOK = true

	// Tick 3: IMMICH_SCAN_QUEUED -> IMMICH_PROCESSING -> LOCAL_CLEANUP_PENDING
	now = now.Add(2 * time.Second)
	pipe.RunOnce(ctx)
	item, _ = st.GetUploadItem(ctx, f.UploadID)
	if item.LifecycleState != store.LifecycleLocalCleanupPending {
		t.Fatalf("expected LOCAL_CLEANUP_PENDING, got %s (err=%s)", item.LifecycleState, item.LastErrorDetail)
	}
	if item.ImmichAssetID != "immich-asset-123" || item.ThumbnailStatus != store.ThumbnailStatusReady {
		t.Fatalf("unexpected immich fields: id=%s thumb=%s", item.ImmichAssetID, item.ThumbnailStatus)
	}

	// Tick 4: LOCAL_CLEANUP_PENDING -> COMPLETED (local file deleted, R2 + union intact!)
	now = now.Add(1 * time.Second)
	pipe.RunOnce(ctx)
	item, _ = st.GetUploadItem(ctx, f.UploadID)
	if item.LifecycleState != store.LifecycleCompleted {
		t.Fatalf("expected COMPLETED, got %s (err=%s)", item.LifecycleState, item.LastErrorDetail)
	}
	if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, 0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected local staged file removed, err=%v", err)
	}
	if _, err := obj.HeadObject(ctx, f.ObjectKey); err != nil {
		t.Fatalf("R2 original must never be deleted by staging cleanup: %v", err)
	}
}

func TestLocalPipelineRetainsFileOnFailuresAndTimeouts(t *testing.T) {
	ctx := context.Background()
	st, svc, pipe, obj, mgr, mounts, immich, gal, rcloneDir, _ := setupLocalEnv(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	pipe.SetClock(func() time.Time { return now })
	svc.SetClock(func() time.Time { return now })

	data := makeJPEG(1024)
	batch, _ := svc.CreateBatchWithMode(ctx, []CreateFileRequest{
		{Filename: "IMG_002.jpg", ContentType: "image/jpeg", Size: int64(len(data))},
	}, store.UploadModeLocal)
	f := batch.Files[0]
	_, err := svc.StageItemContent(ctx, batch.BatchID, f.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}

	// 1. R2 upload failure keeps staged file.
	obj.putErr = errors.New("r2 transient outage")
	pipe.RunOnce(ctx)
	if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data))); err != nil {
		t.Fatalf("staged file must be retained on R2 upload failure: %v", err)
	}
	obj.putErr = nil

	// Advance clock and recover from UPLOADING_TO_R2 -> R2_VERIFIED.
	now = now.Add(time.Second)
	pipe.RunOnce(ctx)
	item, _ := st.GetUploadItem(ctx, f.UploadID)
	if item.LifecycleState != store.LifecycleR2Verified {
		t.Fatalf("expected recovery to R2_VERIFIED, got %s", item.LifecycleState)
	}

	// 2. Unhealthy mergerfs mount blocks Immich scan submission.
	dst := filepath.Join(rcloneDir, filepath.FromSlash(f.ObjectKey))
	_ = os.MkdirAll(filepath.Dir(dst), 0o755)
	_ = os.WriteFile(dst, data, 0o644)
	mounts.mergerFSErr = errors.New("mergerfs empty")
	pipe.RunOnce(ctx)
	if gal.calls != 0 {
		t.Fatalf("must not trigger Immich scan when mergerfs mount is unhealthy")
	}
	mounts.mergerFSErr = nil

	// Proceed to IMMICH_SCAN_QUEUED.
	now = now.Add(time.Second)
	pipe.RunOnce(ctx)
	item, _ = st.GetUploadItem(ctx, f.UploadID)
	if item.LifecycleState != store.LifecycleImmichScanQueued {
		t.Fatalf("expected IMMICH_SCAN_QUEUED, got %s", item.LifecycleState)
	}

	// 3. Immich processing timeout MUST retain local staged file (never delete).
	immich.asset = nil
	now = now.Add(10 * time.Minute)
	pipe.RunOnce(ctx)
	item, _ = st.GetUploadItem(ctx, f.UploadID)
	if item.ThumbnailStatus != store.ThumbnailStatusUnverified || item.LocalCleanupStatus != store.CleanupStatusRetained {
		t.Fatalf("expected unverified/retained after timeout, got thumb=%s cleanup=%s", item.ThumbnailStatus, item.LocalCleanupStatus)
	}
	if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data))); err != nil {
		t.Fatalf("staged file must never be deleted on processing timeout: %v", err)
	}
}

func TestLocalPipelineRetainsWhenR2UnavailableDuringCleanup(t *testing.T) {
	ctx := context.Background()
	st, svc, pipe, obj, mgr, _, immich, _, rcloneDir, unionDir := setupLocalEnv(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	pipe.SetClock(func() time.Time { return now })
	svc.SetClock(func() time.Time { return now })

	data := makeJPEG(1024)
	batch, _ := svc.CreateBatchWithMode(ctx, []CreateFileRequest{
		{Filename: "IMG_003.jpg", ContentType: "image/jpeg", Size: int64(len(data))},
	}, store.UploadModeLocal)
	f := batch.Files[0]
	_, _ = svc.StageItemContent(ctx, batch.BatchID, f.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data)))
	for _, mnt := range []string{rcloneDir, unionDir} {
		dst := filepath.Join(mnt, filepath.FromSlash(f.ObjectKey))
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		_ = os.WriteFile(dst, data, 0o644)
	}
	immich.asset = &gallery.AssetDetail{
		ID:           "asset-3",
		OriginalPath: "/external/photos/" + f.ObjectKey,
		HasMetadata:  true,
		Thumbhash:    "hash",
	}
	immich.thumbOK = true
	immich.prevOK = true

	// Drive to LOCAL_CLEANUP_PENDING.
	for i := 0; i < 3; i++ {
		now = now.Add(2 * time.Second)
		pipe.RunOnce(ctx)
	}
	item, _ := st.GetUploadItem(ctx, f.UploadID)
	if item.LifecycleState != store.LifecycleLocalCleanupPending {
		t.Fatalf("expected LOCAL_CLEANUP_PENDING, got %s", item.LifecycleState)
	}

	// Simulate R2 outage during cleanup check -> MUST retain local copy.
	obj.headErr = errors.New("r2 unreachable")
	now = now.Add(2 * time.Second)
	pipe.RunOnce(ctx)
	item, _ = st.GetUploadItem(ctx, f.UploadID)
	if item.LocalCleanupStatus != store.CleanupStatusRetained {
		t.Fatalf("expected retained cleanup status, got %s", item.LocalCleanupStatus)
	}
	if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data))); err != nil {
		t.Fatalf("local file must be retained when R2 unavailable during cleanup: %v", err)
	}
}

func TestLocalPipelineFlushSafeStagingRemovesOnlyR2Verified(t *testing.T) {
	ctx := context.Background()
	st, svc, pipe, obj, mgr, _, _, _, _, _ := setupLocalEnv(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	pipe.SetClock(func() time.Time { return now })
	svc.SetClock(func() time.Time { return now })

	data := makeJPEG(1024)
	batch, _ := svc.CreateBatchWithMode(ctx, []CreateFileRequest{
		{Filename: "verified.jpg", ContentType: "image/jpeg", Size: int64(len(data))},
		{Filename: "unverified.jpg", ContentType: "image/jpeg", Size: int64(len(data))},
	}, store.UploadModeLocal)
	verifiedFile := batch.Files[0]
	unverifiedFile := batch.Files[1]
	_, _ = svc.StageItemContent(ctx, batch.BatchID, verifiedFile.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data)))
	_, _ = svc.StageItemContent(ctx, batch.BatchID, unverifiedFile.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data)))

	// Upload & verify ONLY the first file in R2.
	pipe.stepUploadToR2(ctx, func() store.UploadItem {
		it, _ := st.GetUploadItem(ctx, verifiedFile.UploadID)
		return *it
	}())

	res, err := pipe.FlushSafeStaging(ctx)
	if err != nil {
		t.Fatalf("FlushSafeStaging failed: %v", err)
	}
	if res.RemovedFiles != 1 || res.SkippedUnverifiedCount != 1 || res.FailedCount != 0 {
		t.Fatalf("unexpected flush result: %+v", res)
	}
	if _, _, err := mgr.VerifyStagedFile("", verifiedFile.ObjectKey, 0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected verified local copy removed, err=%v", err)
	}
	if _, _, err := mgr.VerifyStagedFile("", unverifiedFile.ObjectKey, int64(len(data))); err != nil {
		t.Fatalf("unverified local copy must be preserved: %v", err)
	}
	if _, err := obj.HeadObject(ctx, verifiedFile.ObjectKey); err != nil {
		t.Fatalf("R2 object must never be deleted by staging flush: %v", err)
	}
}

func TestLocalPipelineUploadsAllFilesToR2BeforeImmichScanTrigger(t *testing.T) {
	ctx := context.Background()
	st, svc, pipe, obj, mgr, mounts, _, gal, rcloneDir, unionDir := setupLocalEnv(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	pipe.SetClock(func() time.Time { return now })
	svc.SetClock(func() time.Time { return now })

	data := makeJPEG(1024)
	reqs := make([]CreateFileRequest, 6)
	for i := range 6 {
		reqs[i] = CreateFileRequest{
			Filename:    "batch_" + string(rune('a'+i)) + ".jpg",
			ContentType: "image/jpeg",
			Size:        int64(len(data)),
			Folder:      "Trips/Goa",
		}
	}
	batch, err := svc.CreateBatchWithMode(ctx, reqs, store.UploadModeLocal)
	if err != nil {
		t.Fatalf("CreateBatchWithMode failed: %v", err)
	}

	// Stage only the first 5 files; leave file 6 in unexpired RECEIVED state.
	for i := range 5 {
		f := batch.Files[i]
		if _, err := svc.StageItemContent(ctx, batch.BatchID, f.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data))); err != nil {
			t.Fatalf("StageItemContent %d failed: %v", i, err)
		}
		for _, mnt := range []string{rcloneDir, unionDir} {
			dst := filepath.Join(mnt, filepath.FromSlash(f.ObjectKey))
			_ = os.MkdirAll(filepath.Dir(dst), 0o755)
			_ = os.WriteFile(dst, data, 0o644)
		}
	}

	// Run multiple ticks: all 5 staged files MUST upload & verify in R2 while remaining on local disk,
	// and Immich scan MUST stay blocked while file 6 is still RECEIVED.
	for range 3 {
		pipe.RunOnce(ctx)
	}
	for i := range 5 {
		f := batch.Files[i]
		it, _ := st.GetUploadItem(ctx, f.UploadID)
		if it.LifecycleState != store.LifecycleR2Verified {
			t.Fatalf("file %d expected R2_VERIFIED, got %s", i, it.LifecycleState)
		}
		if _, err := obj.HeadObject(ctx, f.ObjectKey); err != nil {
			t.Fatalf("file %d must exist in R2: %v", i, err)
		}
		if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data))); err != nil {
			t.Fatalf("file %d must remain in local storage before scan: %v", i, err)
		}
	}
	if gal.calls != 0 || mounts.refreshCalls != 0 {
		t.Fatalf("must not refresh cache or trigger Immich scan while uploads remain, got scan=%d refresh=%d", gal.calls, mounts.refreshCalls)
	}

	// Now stage file 6 and verify tick 1 uploads file 6 to R2 (still no scan),
	// and tick 2 performs ONE batched cache refresh + ONE Immich scan for ALL 6 files!
	f6 := batch.Files[5]
	if _, err := svc.StageItemContent(ctx, batch.BatchID, f6.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data))); err != nil {
		t.Fatalf("StageItemContent 6 failed: %v", err)
	}
	for _, mnt := range []string{rcloneDir, unionDir} {
		dst := filepath.Join(mnt, filepath.FromSlash(f6.ObjectKey))
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		_ = os.WriteFile(dst, data, 0o644)
	}

	pipe.RunOnce(ctx) // uploads file 6 to R2 -> R2_VERIFIED
	if gal.calls != 0 {
		t.Fatalf("must not trigger Immich scan in the same tick before final R2 verification completes, got %d", gal.calls)
	}

	pipe.RunOnce(ctx) // all 6 are now R2_VERIFIED -> 1 batched refresh + 1 scan for all 6!
	if gal.calls != 1 || mounts.refreshCalls != 1 {
		t.Fatalf("expected 1 scan & 1 batched refresh for all 6 files, got scan=%d refresh=%d", gal.calls, mounts.refreshCalls)
	}
	if len(gal.keys) != 6 {
		t.Fatalf("expected all 6 keys passed to Immich scan, got %d", len(gal.keys))
	}
	for i := range 6 {
		f := batch.Files[i]
		if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data))); err != nil {
			t.Fatalf("file %d must still be kept in local storage during Immich scan: %v", i, err)
		}
	}
}

func TestLocalPipelineFlushSafeStagingRunsConcurrentlyAndRespectsBudget(t *testing.T) {
	ctx := context.Background()
	st, svc, pipe, obj, mgr, _, _, _, _, _ := setupLocalEnv(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	pipe.SetClock(func() time.Time { return now })
	svc.SetClock(func() time.Time { return now })

	data := makeJPEG(1024)
	reqs := make([]CreateFileRequest, 10)
	for i := range 10 {
		reqs[i] = CreateFileRequest{
			Filename:    "flush_" + string(rune('a'+i)) + ".jpg",
			ContentType: "image/jpeg",
			Size:        int64(len(data)),
		}
	}
	batch, err := svc.CreateBatchWithMode(ctx, reqs, store.UploadModeLocal)
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range batch.Files {
		if _, err := svc.StageItemContent(ctx, batch.BatchID, f.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data))); err != nil {
			t.Fatal(err)
		}
		if i < 8 {
			it, _ := st.GetUploadItem(ctx, f.UploadID)
			pipe.stepUploadToR2(ctx, *it)
		}
	}

	res, err := pipe.FlushSafeStaging(ctx)
	if err != nil {
		t.Fatalf("FlushSafeStaging failed: %v", err)
	}
	if res.RemovedFiles != 8 || res.SkippedUnverifiedCount != 2 || res.FailedCount != 0 {
		t.Fatalf("unexpected concurrent flush result: %+v", res)
	}
	for i, f := range batch.Files {
		_, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data)))
		if i < 8 && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("verified file %d should be removed locally, err=%v", i, err)
		}
		if i >= 8 && err != nil {
			t.Fatalf("unverified file %d must stay locally, err=%v", i, err)
		}
		if i < 8 {
			if _, headErr := obj.HeadObject(ctx, f.ObjectKey); headErr != nil {
				t.Fatalf("R2 file %d must remain intact, err=%v", i, headErr)
			}
		}
	}
}

func TestLocalPipelineStaleReceivedItemDoesNotBlockImmichScan(t *testing.T) {
	ctx := context.Background()
	_, svc, pipe, _, _, mounts, _, gal, rcloneDir, unionDir := setupLocalEnv(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	pipe.SetClock(func() time.Time { return now })
	svc.SetClock(func() time.Time { return now })

	data := makeJPEG(1024)
	batch, err := svc.CreateBatchWithMode(ctx, []CreateFileRequest{
		{Filename: "ok.jpg", ContentType: "image/jpeg", Size: int64(len(data)), Folder: "Trips/Goa"},
		{Filename: "abandoned.jpg", ContentType: "image/jpeg", Size: int64(len(data)), Folder: "Trips/Goa"},
	}, store.UploadModeLocal)
	if err != nil {
		t.Fatal(err)
	}
	okFile := batch.Files[0]
	if _, err := svc.StageItemContent(ctx, batch.BatchID, okFile.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data))); err != nil {
		t.Fatal(err)
	}
	for _, mnt := range []string{rcloneDir, unionDir} {
		dst := filepath.Join(mnt, filepath.FromSlash(okFile.ObjectKey))
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		_ = os.WriteFile(dst, data, 0o644)
	}

	// Upload okFile to R2 while abandoned.jpg stays in RECEIVED.
	pipe.RunOnce(ctx)
	if gal.calls != 0 {
		t.Fatalf("expected scan deferred initially while batch is fresh")
	}

	// Still within 60s of batch activity -> scan waits for abandoned.jpg.
	now = now.Add(30 * time.Second)
	pipe.RunOnce(ctx)
	if gal.calls != 0 {
		t.Fatalf("expected scan still deferred within 60s client activity window")
	}

	// After >60s with no client upload activity -> abandoned RECEIVED item must NOT block Immich scan!
	now = now.Add(35 * time.Second)
	pipe.RunOnce(ctx)
	if gal.calls != 1 || mounts.refreshCalls != 1 {
		t.Fatalf("expected scan triggered after stale RECEIVED window expired, got scan=%d refresh=%d", gal.calls, mounts.refreshCalls)
	}
}
