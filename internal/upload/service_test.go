package upload

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"photo-vault/internal/storage"
	"photo-vault/internal/store"
)

type memObject struct {
	data        []byte
	contentType string
	etag        string
	modTime     time.Time
}

type memStorage struct {
	mu      sync.Mutex
	prefix  string
	objects map[string]memObject
	listOps atomic.Int32
}

func newMemStorage(prefix string) *memStorage {
	return &memStorage{
		prefix:  prefix,
		objects: make(map[string]memObject),
	}
}

func (m *memStorage) Prefix() string { return m.prefix }

func (m *memStorage) PresignPut(_ context.Context, key, contentType string, ttl time.Duration) (*storage.PresignedRequest, error) {
	if err := storage.ValidateKey(m.prefix, key); err != nil {
		return nil, err
	}
	return &storage.PresignedRequest{
		URL:       "https://example.r2.cloudflarestorage.com/" + key + "?sig=mock",
		Method:    "PUT",
		Headers:   map[string]string{"Content-Type": contentType},
		ExpiresAt: time.Now().UTC().Add(ttl),
	}, nil
}

func (m *memStorage) PresignGet(_ context.Context, key, _ string, ttl time.Duration) (*storage.PresignedRequest, error) {
	if err := storage.ValidateKey(m.prefix, key); err != nil {
		return nil, err
	}
	return &storage.PresignedRequest{
		URL:       "https://example.r2.cloudflarestorage.com/" + key + "?get=mock",
		Method:    "GET",
		Headers:   map[string]string{},
		ExpiresAt: time.Now().UTC().Add(ttl),
	}, nil
}

func (m *memStorage) HeadObject(_ context.Context, key string) (*storage.ObjectInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	obj, ok := m.objects[key]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return &storage.ObjectInfo{
		Key:          key,
		Size:         int64(len(obj.data)),
		ETag:         obj.etag,
		ContentType:  obj.contentType,
		LastModified: obj.modTime,
	}, nil
}

func (m *memStorage) GetObjectRange(_ context.Context, key string, start, end int64) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	obj, ok := m.objects[key]
	if !ok {
		return nil, storage.ErrNotFound
	}
	if int(start) >= len(obj.data) {
		return []byte{}, nil
	}
	if int(end)+1 > len(obj.data) {
		end = int64(len(obj.data) - 1)
	}
	return append([]byte(nil), obj.data[start:end+1]...), nil
}

func (m *memStorage) ListObjects(_ context.Context, _ string, _ int32) (*storage.ListPage, error) {
	m.listOps.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	objs := make([]storage.ObjectInfo, 0, len(m.objects))
	for k, v := range m.objects {
		objs = append(objs, storage.ObjectInfo{
			Key:          k,
			Size:         int64(len(v.data)),
			ETag:         v.etag,
			ContentType:  v.contentType,
			LastModified: v.modTime,
		})
	}
	return &storage.ListPage{Objects: objs}, nil
}

func (m *memStorage) DeleteObject(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
}

func (m *memStorage) CalculateUsage(ctx context.Context) (*storage.UsageStats, error) {
	page, err := m.ListObjects(ctx, "", 1000)
	if err != nil {
		return nil, err
	}
	var st storage.UsageStats
	for _, o := range page.Objects {
		st.TotalBytes += o.Size
		st.ObjectCount++
	}
	return &st, nil
}

func (m *memStorage) CheckConnectivity(context.Context) error { return nil }

type recordingGallery struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (g *recordingGallery) RequestSync(_ context.Context, _ string, _ []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	return g.err
}

func TestUploadBatchLifecycleAndIdempotency(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	objStore := newMemStorage("galleries/personal/")
	gal := &recordingGallery{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	jpegBytes := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, make([]byte, 96)...)
	svc := NewService(st, objStore, gal, logger, Config{
		MaxUploadSizeBytes: 1024,
		MaxBatchSize:       5,
		MaxStorageBytes:    250,
		PresignedURLTTL:    10 * time.Minute,
		AllowedMIMETypes:   []string{"image/jpeg", "image/png"},
		UsageCacheTTL:      5 * time.Minute,
	})

	// Quota check: declaring 300 > 250 must fail.
	if _, err := svc.CreateBatch(ctx, []CreateFileRequest{
		{Filename: "big.jpg", ContentType: "image/jpeg", Size: 300},
	}); err == nil {
		t.Fatal("expected quota exceeded error")
	} else {
		var qErr *QuotaExceededError
		if !errors.As(err, &qErr) {
			t.Fatalf("expected QuotaExceededError, got %T: %v", err, err)
		}
	}

	// Create valid batch reserving 100 bytes.
	batch, err := svc.CreateBatch(ctx, []CreateFileRequest{
		{Filename: "IMG_001.jpg", ContentType: "image/jpeg", Size: int64(len(jpegBytes))},
	})
	if err != nil {
		t.Fatalf("CreateBatch failed: %v", err)
	}
	key := batch.Files[0].ObjectKey

	// Second batch asking for 200 bytes should fail because 100 is reserved (100+200 > 250).
	if _, err := svc.CreateBatch(ctx, []CreateFileRequest{
		{Filename: "IMG_002.jpg", ContentType: "image/jpeg", Size: 200},
	}); err == nil {
		t.Fatal("expected quota reservation to block second batch")
	}

	// Simulate valid direct browser upload to R2.
	objStore.mu.Lock()
	objStore.objects[key] = memObject{data: jpegBytes, contentType: "image/jpeg", etag: "etag1", modTime: time.Now().UTC()}
	objStore.mu.Unlock()

	// Uploads are completely decoupled from Immich: R2 verification succeeds with no gallery sync call.
	gal.err = errors.New("immich offline")
	comp, err := svc.CompleteBatch(ctx, batch.BatchID, nil)
	if err != nil {
		t.Fatalf("CompleteBatch failed: %v", err)
	}
	if comp.Status != store.BatchStatusCompleted || comp.CompletedCount != 1 {
		t.Fatalf("unexpected completion state: %+v", comp)
	}
	if comp.GallerySyncScheduled {
		t.Fatalf("expected GallerySyncScheduled=false (decoupled from Immich)")
	}
	if comp.GallerySyncError != "" {
		t.Fatalf("expected empty GallerySyncError, got %q", comp.GallerySyncError)
	}
	if gal.calls != 0 {
		t.Fatalf("expected 0 automatic gallery sync calls, got %d", gal.calls)
	}

	// Duplicate completion call must remain idempotent and never trigger gallery sync.
	comp2, err := svc.CompleteBatch(ctx, batch.BatchID, nil)
	if err != nil {
		t.Fatalf("duplicate CompleteBatch failed: %v", err)
	}
	if comp2.Status != store.BatchStatusCompleted || gal.calls != 0 {
		t.Fatalf("expected idempotent completion with 0 sync calls, got status=%s calls=%d", comp2.Status, gal.calls)
	}

	// Re-uploading the same filename must be idempotently skipped (never uploaded twice).
	dupBatch, err := svc.CreateBatch(ctx, []CreateFileRequest{
		{Filename: "IMG_001.jpg", ContentType: "image/jpeg", Size: int64(len(jpegBytes))},
		{Filename: "brand-new.jpg", ContentType: "image/jpeg", Size: int64(len(jpegBytes))},
		{Filename: "brand-new.jpg", ContentType: "image/jpeg", Size: int64(len(jpegBytes))},
	})
	if err != nil {
		t.Fatalf("CreateBatch with duplicates failed: %v", err)
	}
	if !dupBatch.Files[0].Skipped || dupBatch.Files[0].SkipReason != "already_exists" {
		t.Fatalf("expected existing file skipped with already_exists, got %+v", dupBatch.Files[0])
	}
	if dupBatch.Files[1].Skipped {
		t.Fatalf("expected first brand-new.jpg NOT skipped, got %+v", dupBatch.Files[1])
	}
	if !dupBatch.Files[2].Skipped || dupBatch.Files[2].SkipReason != "duplicate_in_batch" {
		t.Fatalf("expected duplicate brand-new.jpg skipped with duplicate_in_batch, got %+v", dupBatch.Files[2])
	}
}

func TestUploadRejectsSpoofedMagicBytesAndWrongSize(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	objStore := newMemStorage("galleries/personal/")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(st, objStore, nil, logger, Config{
		MaxUploadSizeBytes: 1024,
		MaxBatchSize:       5,
		MaxStorageBytes:    4096,
		PresignedURLTTL:    10 * time.Minute,
		AllowedMIMETypes:   []string{"image/jpeg", "image/png"},
		UsageCacheTTL:      5 * time.Minute,
	})

	batch, err := svc.CreateBatch(ctx, []CreateFileRequest{
		{Filename: "spoof.png", ContentType: "image/png", Size: 16},
		{Filename: "wrongsize.jpg", ContentType: "image/jpeg", Size: 32},
	})
	if err != nil {
		t.Fatal(err)
	}

	spoofKey := batch.Files[0].ObjectKey
	wrongKey := batch.Files[1].ObjectKey
	objStore.mu.Lock()
	objStore.objects[spoofKey] = memObject{data: []byte("not-a-real-png!!"), contentType: "image/png", etag: "e1"}
	objStore.objects[wrongKey] = memObject{data: []byte{0xFF, 0xD8, 0xFF, 0xE0}, contentType: "image/jpeg", etag: "e2"}
	objStore.mu.Unlock()

	comp, err := svc.CompleteBatch(ctx, batch.BatchID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if comp.Status != store.BatchStatusFailed || comp.FailedCount != 2 {
		t.Fatalf("expected both uploads to fail verification, got %+v", comp)
	}
	objStore.mu.Lock()
	remaining := len(objStore.objects)
	objStore.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected invalid uploaded objects to be deleted, %d remain", remaining)
	}
}

func TestCreateBatchWithFolderPrefix(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	objStore := newMemStorage("")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(st, objStore, nil, logger, Config{
		MaxUploadSizeBytes: 1024,
		MaxBatchSize:       5,
		MaxStorageBytes:    4096,
		PresignedURLTTL:    10 * time.Minute,
		AllowedMIMETypes:   []string{"image/jpeg"},
		UsageCacheTTL:      5 * time.Minute,
	})

	batch, err := svc.CreateBatch(ctx, []CreateFileRequest{
		{Filename: "beach.jpg", ContentType: "image/jpeg", Size: 64, Folder: "Trips/Goa"},
	})
	if err != nil {
		t.Fatalf("CreateBatch with folder failed: %v", err)
	}
	if !strings.HasPrefix(batch.Files[0].ObjectKey, "Trips/Goa/") {
		t.Fatalf("expected object key under Trips/Goa/, got %q", batch.Files[0].ObjectKey)
	}

	if _, err := svc.CreateBatch(ctx, []CreateFileRequest{
		{Filename: "bad.jpg", ContentType: "image/jpeg", Size: 64, Folder: "../escape"},
	}); err == nil {
		t.Fatal("expected traversal folder to fail validation")
	} else {
		var valErr *ValidationError
		if !errors.As(err, &valErr) {
			t.Fatalf("expected ValidationError, got %T: %v", err, err)
		}
	}
}

func TestUploadAcceptsMislabeledAllowedImageAndRejectsCrossFamily(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	objStore := newMemStorage("galleries/personal/")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(st, objStore, nil, logger, Config{
		MaxUploadSizeBytes: 1024,
		MaxBatchSize:       5,
		MaxStorageBytes:    4096,
		PresignedURLTTL:    10 * time.Minute,
		AllowedMIMETypes:   []string{"image/jpeg", "image/webp", "video/mp4"},
		UsageCacheTTL:      5 * time.Minute,
	})

	webpData := []byte("RIFF\x10\x00\x00\x00WEBPVP8 ")
	mp4Data := []byte("\x00\x00\x00\x20ftypisom\x00\x00\x02\x00isomiso2mp41")
	pngData := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00}

	batch, err := svc.CreateBatch(ctx, []CreateFileRequest{
		{Filename: "whatsapp.jpg", ContentType: "image/jpeg", Size: int64(len(webpData))},
		{Filename: "not-a-jpg.jpg", ContentType: "image/jpeg", Size: int64(len(mp4Data))},
		{Filename: "disallowed-png.jpg", ContentType: "image/jpeg", Size: int64(len(pngData))},
	})
	if err != nil {
		t.Fatal(err)
	}

	objStore.mu.Lock()
	objStore.objects[batch.Files[0].ObjectKey] = memObject{data: webpData, contentType: "image/jpeg", etag: "e1"}
	objStore.objects[batch.Files[1].ObjectKey] = memObject{data: mp4Data, contentType: "image/jpeg", etag: "e2"}
	objStore.objects[batch.Files[2].ObjectKey] = memObject{data: pngData, contentType: "image/jpeg", etag: "e3"}
	objStore.mu.Unlock()

	comp, err := svc.CompleteBatch(ctx, batch.BatchID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if comp.CompletedCount != 1 || comp.FailedCount != 2 {
		t.Fatalf("expected 1 completed (mislabeled webp) and 2 failed (cross-family mp4, disallowed png), got %+v", comp)
	}
	var webpItem ItemStatusView
	for _, it := range comp.Items {
		if it.UploadID == batch.Files[0].UploadID {
			webpItem = it
		}
	}
	if webpItem.Status != store.ItemStatusCompleted {
		t.Fatalf("expected mislabeled webp-as-jpg to succeed, got %+v", webpItem)
	}
	objStore.mu.Lock()
	_, kept := objStore.objects[batch.Files[0].ObjectKey]
	remaining := len(objStore.objects)
	objStore.mu.Unlock()
	if !kept || remaining != 1 {
		t.Fatalf("expected only valid webp object kept in storage, kept=%v remaining=%d", kept, remaining)
	}
}
