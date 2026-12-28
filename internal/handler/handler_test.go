package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"photo-vault/internal/auth"
	"photo-vault/internal/gallery"
	"photo-vault/internal/handler"
	"photo-vault/internal/middleware"
	"photo-vault/internal/server"
	"photo-vault/internal/storage"
	"photo-vault/internal/store"
	"photo-vault/internal/upload"
)

type fakeStorage struct {
	mu      sync.Mutex
	prefix  string
	objects map[string][]byte
	health  atomic.Int32
}

func (f *fakeStorage) Prefix() string { return f.prefix }

func (f *fakeStorage) PresignPut(_ context.Context, key, contentType string, ttl time.Duration) (*storage.PresignedRequest, error) {
	return &storage.PresignedRequest{
		URL:       "https://r2.test/" + key,
		Method:    "PUT",
		Headers:   map[string]string{"Content-Type": contentType},
		ExpiresAt: time.Now().UTC().Add(ttl),
	}, nil
}

func (f *fakeStorage) PresignGet(_ context.Context, key, _ string, ttl time.Duration) (*storage.PresignedRequest, error) {
	return &storage.PresignedRequest{
		URL:       "https://r2.test/" + key + "?download=1",
		Method:    "GET",
		Headers:   map[string]string{},
		ExpiresAt: time.Now().UTC().Add(ttl),
	}, nil
}

func (f *fakeStorage) HeadObject(_ context.Context, key string) (*storage.ObjectInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.objects[key]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return &storage.ObjectInfo{Key: key, Size: int64(len(b)), ContentType: "image/jpeg", ETag: "etag"}, nil
}

func (f *fakeStorage) GetObjectRange(_ context.Context, key string, start, end int64) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.objects[key]
	if !ok {
		return nil, storage.ErrNotFound
	}
	if int(end)+1 > len(b) {
		end = int64(len(b) - 1)
	}
	return b[start : end+1], nil
}

func (f *fakeStorage) ListObjects(_ context.Context, cursor string, maxKeys int32) (*storage.ListPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var objs []storage.ObjectInfo
	for k, v := range f.objects {
		if cursor != "" && k <= cursor {
			continue
		}
		objs = append(objs, storage.ObjectInfo{Key: k, Size: int64(len(v)), ETag: "etag"})
		if int32(len(objs)) >= maxKeys {
			return &storage.ListPage{Objects: objs, NextContinuationToken: k, IsTruncated: true}, nil
		}
	}
	return &storage.ListPage{Objects: objs}, nil
}

func (f *fakeStorage) DeleteObject(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, key)
	return nil
}

func (f *fakeStorage) CalculateUsage(context.Context) (*storage.UsageStats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var st storage.UsageStats
	for _, v := range f.objects {
		st.TotalBytes += int64(len(v))
		st.ObjectCount++
	}
	return &st, nil
}

func (f *fakeStorage) CheckConnectivity(context.Context) error {
	f.health.Add(1)
	return nil
}

type noopRclone struct{}

func (noopRclone) CheckAvailable(context.Context) error                 { return nil }
func (noopRclone) Forget(context.Context, []string) error               { return nil }
func (noopRclone) Refresh(context.Context, []string) error              { return nil }
func (noopRclone) ConfirmPathState(context.Context, string, bool) error { return nil }

type noopImmich struct{}

func (noopImmich) ScanLibrary(context.Context) error                        { return nil }
func (noopImmich) IsLibraryScanRunning(context.Context) (bool, bool, error) { return false, false, nil }

func TestEndToEndHTTPFlow(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	hash, err := auth.HashPassword("super-secret")
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	objStore := &fakeStorage{prefix: "galleries/personal/", objects: map[string][]byte{
		"galleries/personal/manual/existing.jpg": {0xFF, 0xD8, 0xFF, 0xE0, 0x01, 0x02},
	}}
	worker := gallery.NewWorker(st, noopRclone{}, noopImmich{}, logger, 50*time.Millisecond)
	if err := worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer worker.Stop(ctx)

	authSvc := auth.NewService(st, "admin", hash, strings.Repeat("z", 32), time.Hour)
	uploadSvc := upload.NewService(st, objStore, worker, logger, upload.Config{
		MaxUploadSizeBytes: 1024 * 1024,
		MaxBatchSize:       10,
		MaxStorageBytes:    10 * 1024 * 1024,
		PresignedURLTTL:    10 * time.Minute,
		AllowedMIMETypes:   []string{"image/jpeg", "image/png"},
		UsageCacheTTL:      time.Minute,
	})

	h := server.NewHandler(server.Dependencies{
		Logger:  logger,
		AuthSvc: authSvc,
		Auth:    handler.NewAuthHandler(authSvc, auth.NewLoginRateLimiter(5, time.Minute), false, false, logger),
		Uploads: handler.NewUploadHandler(uploadSvc, logger),
		Photos:  handler.NewPhotoHandler(objStore, uploadSvc, worker, 10*time.Minute, logger),
		Storage: handler.NewStorageHandler(uploadSvc, logger),
		Gallery: handler.NewGalleryHandler(worker, logger),
		Health: handler.NewHealthHandler(
			func(c context.Context) error { _, err := st.GetGallerySyncState(c); return err },
			objStore.CheckConnectivity,
			time.Minute,
		),
	})

	ts := httptest.NewServer(h)
	defer ts.Close()

	// Healthz makes zero R2 calls; Readyz caches R2 connectivity.
	for i := 0; i < 3; i++ {
		resp, err := http.Get(ts.URL + "/healthz")
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("healthz failed: %v", err)
		}
		_ = resp.Body.Close()
	}
	if objStore.health.Load() != 0 {
		t.Fatalf("healthz must not call R2")
	}
	for i := 0; i < 3; i++ {
		resp, err := http.Get(ts.URL + "/readyz")
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("readyz failed: %v", err)
		}
		_ = resp.Body.Close()
	}
	if objStore.health.Load() != 1 {
		t.Fatalf("expected cached R2 health check (1 call), got %d", objStore.health.Load())
	}

	// Protected route rejects unauthenticated access.
	resp, err := http.Get(ts.URL + "/api/v1/photos")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated request, got %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// Login and capture cookie + CSRF token.
	loginBody := `{"username":"admin","password":"super-secret"}`
	resp, err = http.Post(ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(loginBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: status=%d err=%v", resp.StatusCode, err)
	}
	var loginResp struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&loginResp); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	cookies := resp.Cookies()
	if len(cookies) == 0 || loginResp.CSRFToken == "" {
		t.Fatalf("expected session cookie and CSRF token")
	}

	// State-changing request without CSRF token must be rejected with 403.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/gallery/scan", nil)
	req.AddCookie(cookies[0])
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF token, got %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// Manual photo uploaded outside app is discoverable via /api/v1/photos.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/photos", nil)
	req.AddCookie(cookies[0])
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("list photos failed: %d err=%v", resp.StatusCode, err)
	}
	var listResp struct {
		Photos []struct {
			PhotoID string `json:"photoId"`
			Key     string `json:"objectKey"`
		} `json:"photos"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listResp); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(listResp.Photos) != 1 || listResp.Photos[0].Key != "galleries/personal/manual/existing.jpg" {
		t.Fatalf("expected manually uploaded photo to be listed, got %+v", listResp.Photos)
	}

	// Presigned download works.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/photos/"+listResp.Photos[0].PhotoID+"/download", nil)
	req.AddCookie(cookies[0])
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("download endpoint failed: %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// Create upload batch with CSRF header.
	createPayload := `{"files":[{"filename":"pic.jpg","contentType":"image/jpeg","size":16}]}`
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/uploads/batches", bytes.NewBufferString(createPayload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(middleware.CSRFHeaderName, loginResp.CSRFToken)
	req.AddCookie(cookies[0])
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create batch failed: %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// Gallery scan endpoint with CSRF succeeds (202 Accepted).
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/gallery/scan", nil)
	req.Header.Set(middleware.CSRFHeaderName, loginResp.CSRFToken)
	req.AddCookie(cookies[0])
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("gallery scan failed: %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()
}
