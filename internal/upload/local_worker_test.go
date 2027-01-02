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
	st, svc, pipe, obj, mgr, mounts, _, gal, rcloneDir, unionDir := setupLocalEnv(t)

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

	// File MUST stay hidden in TempPath before R2 upload finishes (never visible in StagingPath/mergerfs).
	if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected file NOT yet published to StagingPath before R2 upload, err=%v", err)
	}
	stagedItem, _ := st.GetUploadItem(ctx, f.UploadID)
	if !mgr.IsTempFile(stagedItem.LocalStagingPath) {
		t.Fatalf("expected LocalStagingPath inside TempPath, got %q", stagedItem.LocalStagingPath)
	}

	// Single tick: STAGED_LOCALLY (temp) -> UPLOADING_TO_R2 -> UPLOADED_TO_R2 -> R2 verified ->
	// atomic move temp -> StagingPath -> COMPLETED. Zero Immich/rclone calls!
	pipe.RunOnce(ctx)
	item, _ := st.GetUploadItem(ctx, f.UploadID)
	if item.LifecycleState != store.LifecycleCompleted {
		t.Fatalf("expected COMPLETED after R2 verification & publish, got %s (err=%s)", item.LifecycleState, item.LastErrorDetail)
	}
	if item.Status != store.ItemStatusCompleted {
		t.Fatalf("expected ItemStatusCompleted once R2 verified, got %s", item.Status)
	}
	if item.R2VerifiedAt == nil {
		t.Fatalf("expected R2VerifiedAt populated")
	}
	if item.LocalCleanupStatus != store.CleanupStatusStaged {
		t.Fatalf("expected local copy retained as staged for manual flush, got %s", item.LocalCleanupStatus)
	}
	if gal.calls != 0 || mounts.refreshCalls != 0 {
		t.Fatalf("expected 0 automatic Immich/rclone calls, got scan=%d refresh=%d", gal.calls, mounts.refreshCalls)
	}
	if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data))); err != nil {
		t.Fatalf("expected verified file published to StagingPath, err=%v", err)
	}
	if _, err := obj.HeadObject(ctx, f.ObjectKey); err != nil {
		t.Fatalf("expected object in R2: %v", err)
	}
	// Further ticks must never delete the local copy automatically.
	now = now.Add(2 * time.Hour)
	pipe.RunOnce(ctx)
	if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data))); err != nil {
		t.Fatalf("local copy must remain on disk until manual flush: %v", err)
	}
	_ = rcloneDir
	_ = unionDir
}

func TestLocalPipelineRetainsFileOnFailuresAndTimeouts(t *testing.T) {
	ctx := context.Background()
	st, svc, pipe, obj, mgr, mounts, _, gal, _, _ := setupLocalEnv(t)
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
	tempItem, _ := st.GetUploadItem(ctx, f.UploadID)

	// 1. Repeated R2 upload failures (> MaxR2Retries) keep file hidden in TempPath and keep retrying (never terminal FAILED).
	obj.putErr = errors.New("r2 transient outage")
	for i := 0; i < 10; i++ {
		pipe.RunOnce(ctx)
		now = now.Add(20 * time.Minute)
	}
	item, _ := st.GetUploadItem(ctx, f.UploadID)
	if item.LifecycleState == store.LifecycleFailed {
		t.Fatalf("transient R2 upload failures must keep retrying instead of terminal FAILED")
	}
	if _, err := mgr.VerifyTempFile(tempItem.LocalStagingPath, int64(len(data))); err != nil {
		t.Fatalf("temp file must be retained on R2 upload failure: %v", err)
	}
	if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, 0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed R2 upload must NEVER appear in mergerfs StagingPath, err=%v", err)
	}
	obj.putErr = nil

	// 2. Once R2 recovers, file uploads, verifies, publishes to StagingPath, and stops without touching Immich/rclone.
	pipe.RunOnce(ctx)
	item, _ = st.GetUploadItem(ctx, f.UploadID)
	if item.LifecycleState != store.LifecycleCompleted {
		t.Fatalf("expected COMPLETED after R2 recovery, got %s (err=%s)", item.LifecycleState, item.LastErrorDetail)
	}
	if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data))); err != nil {
		t.Fatalf("expected file published to StagingPath after R2 recovery: %v", err)
	}
	if gal.calls != 0 || mounts.refreshCalls != 0 {
		t.Fatalf("expected 0 automatic Immich/rclone calls, got scan=%d refresh=%d", gal.calls, mounts.refreshCalls)
	}
}

func TestLocalPipelineRetainsWhenR2UnavailableDuringCleanup(t *testing.T) {
	ctx := context.Background()
	st, svc, pipe, obj, mgr, _, _, _, _, _ := setupLocalEnv(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	pipe.SetClock(func() time.Time { return now })
	svc.SetClock(func() time.Time { return now })

	data := makeJPEG(1024)
	batch, _ := svc.CreateBatchWithMode(ctx, []CreateFileRequest{
		{Filename: "IMG_003.jpg", ContentType: "image/jpeg", Size: int64(len(data))},
	}, store.UploadModeLocal)
	f := batch.Files[0]
	_, _ = svc.StageItemContent(ctx, batch.BatchID, f.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data)))
	pipe.RunOnce(ctx)
	item, _ := st.GetUploadItem(ctx, f.UploadID)
	if item.LifecycleState != store.LifecycleCompleted {
		t.Fatalf("expected COMPLETED, got %s", item.LifecycleState)
	}

	// Simulate R2 outage during manual flush -> MUST retain local copy.
	obj.headErr = errors.New("r2 unreachable")
	res, err := pipe.FlushSafeStaging(ctx)
	if err != nil {
		t.Fatalf("FlushSafeStaging failed: %v", err)
	}
	if res.RemovedFiles != 0 || res.SkippedUnverifiedCount != 1 {
		t.Fatalf("expected file skipped when R2 unavailable, got %+v", res)
	}
	if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data))); err != nil {
		t.Fatalf("local file must be retained when R2 unavailable during flush: %v", err)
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
	unverifiedItem, _ := st.GetUploadItem(ctx, unverifiedFile.UploadID)
	// Age temp file mtime far in the past to confirm manual flush STILL protects DB-tracked temp files!
	oldTime := now.Add(-48 * time.Hour)
	_ = os.Chtimes(unverifiedItem.LocalStagingPath, oldTime, oldTime)

	res, err := pipe.FlushSafeStaging(ctx)
	if err != nil {
		t.Fatalf("FlushSafeStaging failed: %v", err)
	}
	if res.RemovedFiles != 1 || res.SkippedUnverifiedCount != 1 || res.FailedCount != 0 || res.TempFilesRemoved != 0 {
		t.Fatalf("unexpected flush result: %+v", res)
	}
	if _, _, err := mgr.VerifyStagedFile("", verifiedFile.ObjectKey, 0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected verified local copy removed, err=%v", err)
	}
	if _, err := mgr.VerifyTempFile(unverifiedItem.LocalStagingPath, int64(len(data))); err != nil {
		t.Fatalf("unverified temp copy must be preserved across flush: %v", err)
	}
	if _, err := obj.HeadObject(ctx, verifiedFile.ObjectKey); err != nil {
		t.Fatalf("R2 object must never be deleted by staging flush: %v", err)
	}
}

func TestLocalPipelineUploadsAllFilesToR2BeforeImmichScanTrigger(t *testing.T) {
	ctx := context.Background()
	st, svc, pipe, obj, mgr, mounts, _, gal, _, _ := setupLocalEnv(t)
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
	for _, f := range batch.Files {
		if _, err := svc.StageItemContent(ctx, batch.BatchID, f.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data))); err != nil {
			t.Fatal(err)
		}
	}

	pipe.RunOnce(ctx)
	pipe.RunOnce(ctx)
	for i, f := range batch.Files {
		item, _ := st.GetUploadItem(ctx, f.UploadID)
		if item.LifecycleState != store.LifecycleCompleted {
			t.Fatalf("file %d expected COMPLETED, got %s", i, item.LifecycleState)
		}
		if _, err := obj.HeadObject(ctx, f.ObjectKey); err != nil {
			t.Fatalf("file %d missing in R2: %v", i, err)
		}
		if _, _, err := mgr.VerifyStagedFile("", f.ObjectKey, int64(len(data))); err != nil {
			t.Fatalf("file %d expected published to StagingPath: %v", i, err)
		}
	}
	if gal.calls != 0 || mounts.refreshCalls != 0 {
		t.Fatalf("expected 0 automatic Immich/rclone calls, got scan=%d refresh=%d", gal.calls, mounts.refreshCalls)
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
		if i >= 8 {
			it, _ := st.GetUploadItem(ctx, f.UploadID)
			if _, tErr := mgr.VerifyTempFile(it.LocalStagingPath, int64(len(data))); tErr != nil {
				t.Fatalf("unverified file %d must stay safely in temp dir, err=%v", i, tErr)
			}
		}
		if i < 8 {
			if _, headErr := obj.HeadObject(ctx, f.ObjectKey); headErr != nil {
				t.Fatalf("R2 file %d must remain intact, err=%v", i, headErr)
			}
		}
	}
}

func TestLocalPipelineFlushSafeStagingRemovesOrphanOnDiskOnlyWhenVerifiedInR2(t *testing.T) {
	ctx := context.Background()
	_, _, pipe, obj, mgr, _, _, _, _, _ := setupLocalEnv(t)
	data := makeJPEG(1024)

	inR2Key := "orphan/in-r2.jpg"
	notInR2Key := "orphan/local-only.jpg"
	for _, k := range []string{inR2Key, notInR2Key} {
		dst := filepath.Join(mgr.StagingPath(), filepath.FromSlash(k))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	obj.objects[inR2Key] = memObject{data: data, contentType: "image/jpeg", etag: `"etag"`, modTime: time.Now().UTC()}

	res, err := pipe.FlushSafeStaging(ctx)
	if err != nil {
		t.Fatalf("FlushSafeStaging failed: %v", err)
	}
	if res.RemovedFiles != 1 || res.SkippedUnverifiedCount != 1 {
		t.Fatalf("unexpected orphan flush result: %+v", res)
	}
	if _, _, err := mgr.VerifyStagedFile("", inR2Key, 0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected R2-verified orphan removed from staging, err=%v", err)
	}
	if _, _, err := mgr.VerifyStagedFile("", notInR2Key, int64(len(data))); err != nil {
		t.Fatalf("expected local-only orphan retained safely: %v", err)
	}
}

func TestLocalPipelineVerifyLocalStagingRequeuesAndDetectsOrphans(t *testing.T) {
	ctx := context.Background()
	st, svc, pipe, obj, mgr, _, _, _, _, _ := setupLocalEnv(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	pipe.SetClock(func() time.Time { return now })
	svc.SetClock(func() time.Time { return now })

	data := makeJPEG(1024)
	batch, err := svc.CreateBatchWithMode(ctx, []CreateFileRequest{
		{Filename: "already_in_r2.jpg", ContentType: "image/jpeg", Size: int64(len(data))},
		{Filename: "needs_reupload.jpg", ContentType: "image/jpeg", Size: int64(len(data))},
	}, store.UploadModeLocal)
	if err != nil {
		t.Fatal(err)
	}
	f1 := batch.Files[0]
	f2 := batch.Files[1]
	if _, err := svc.StageItemContent(ctx, batch.BatchID, f1.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StageItemContent(ctx, batch.BatchID, f2.UploadID, bytes.NewReader(data), "image/jpeg", int64(len(data))); err != nil {
		t.Fatal(err)
	}

	// Simulate both items marked FAILED before re-verification; f1 actually exists in R2, f2 does not.
	for _, f := range []PresignedFile{f1, f2} {
		it, _ := st.GetUploadItem(ctx, f.UploadID)
		it.LifecycleState = store.LifecycleFailed
		it.Status = store.ItemStatusFailed
		it.R2VerifiedAt = nil
		it.NextAttemptAt = nil
		_ = st.UpdateUploadItemLifecycle(ctx, *it)
	}
	obj.objects[f1.ObjectKey] = memObject{data: data, contentType: "image/jpeg", etag: `"etag1"`, modTime: now}

	// Add two untracked files in StagingPath: one in R2, one local-only.
	orphanInR2 := "orphan/synced.jpg"
	orphanLocalOnly := "orphan/unsynced.jpg"
	for _, k := range []string{orphanInR2, orphanLocalOnly} {
		dst := filepath.Join(mgr.StagingPath(), filepath.FromSlash(k))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	obj.objects[orphanInR2] = memObject{data: data, contentType: "image/jpeg", etag: `"etag2"`, modTime: now}

	res, err := pipe.VerifyLocalStaging(ctx)
	if err != nil {
		t.Fatalf("VerifyLocalStaging failed: %v", err)
	}
	if res.CheckedDBItems != 2 || res.VerifiedInR2 != 1 || res.RequeuedForR2 != 1 || res.OrphansInR2 != 1 || res.OrphansOnDisk != 1 || res.FailedChecks != 0 {
		t.Fatalf("unexpected verify result: %+v", res)
	}
	// f1 must now be COMPLETED and published to StagingPath.
	it1, _ := st.GetUploadItem(ctx, f1.UploadID)
	if it1.LifecycleState != store.LifecycleCompleted || it1.R2VerifiedAt == nil {
		t.Fatalf("expected f1 promoted to COMPLETED, got %s", it1.LifecycleState)
	}
	if _, _, err := mgr.VerifyStagedFile("", f1.ObjectKey, int64(len(data))); err != nil {
		t.Fatalf("expected f1 published to StagingPath: %v", err)
	}
	// f2 must be re-queued to STAGED_LOCALLY so the worker uploads it.
	it2, _ := st.GetUploadItem(ctx, f2.UploadID)
	if it2.LifecycleState != store.LifecycleStagedLocally || it2.Status != store.ItemStatusPending {
		t.Fatalf("expected f2 re-queued to STAGED_LOCALLY/pending, got %s/%s", it2.LifecycleState, it2.Status)
	}
	// RunOne tick now uploads & verifies f2 cleanly.
	pipe.RunOnce(ctx)
	it2, _ = st.GetUploadItem(ctx, f2.UploadID)
	if it2.LifecycleState != store.LifecycleCompleted {
		t.Fatalf("expected f2 COMPLETED after re-queued upload, got %s", it2.LifecycleState)
	}
	// Verification must never delete any local file.
	if _, _, err := mgr.VerifyStagedFile("", orphanLocalOnly, int64(len(data))); err != nil {
		t.Fatalf("expected local-only orphan preserved: %v", err)
	}
}
