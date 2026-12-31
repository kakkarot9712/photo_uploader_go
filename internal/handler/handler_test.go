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
	return f.ListPrefix(context.Background(), "", cursor, maxKeys, false)
}

func (f *fakeStorage) ListPrefix(_ context.Context, relPrefix, cursor string, maxKeys int32, useDelimiter bool) (*storage.ListPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fullPrefix := f.prefix + relPrefix
	var objs []storage.ObjectInfo
	seen := make(map[string]struct{})
	var folders []string
	for k, v := range f.objects {
		if fullPrefix != "" && !strings.HasPrefix(k, fullPrefix) {
			continue
		}
		if cursor != "" && k <= cursor {
			continue
		}
		if useDelimiter {
			rest := strings.TrimPrefix(k, fullPrefix)
			if idx := strings.IndexByte(rest, '/'); idx >= 0 {
				folder := relPrefix + rest[:idx+1]
				if _, ok := seen[folder]; !ok {
					seen[folder] = struct{}{}
					folders = append(folders, folder)
				}
				continue
			}
		}
		objs = append(objs, storage.ObjectInfo{Key: k, Size: int64(len(v)), ETag: "etag"})
		if int32(len(objs)) >= maxKeys {
			return &storage.ListPage{Objects: objs, CommonPrefixes: folders, NextContinuationToken: k, IsTruncated: true}, nil
		}
	}
	return &storage.ListPage{Objects: objs, CommonPrefixes: folders}, nil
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
		Logger:             logger,
		AuthSvc:            authSvc,
		CORSAllowedOrigins: []string{"https://app.example.ts.net", "capacitor://localhost"},
		Auth:               handler.NewAuthHandler(authSvc, auth.NewLoginRateLimiter(5, time.Minute), false, logger),
		Uploads:            handler.NewUploadHandler(uploadSvc, logger),
		Photos:             handler.NewPhotoHandler(objStore, uploadSvc, worker, 10*time.Minute, logger),
		Storage:            handler.NewStorageHandler(uploadSvc, logger),
		Gallery:            handler.NewGalleryHandler(worker, logger),
		Meta:               handler.NewMetaHandler("1.2.3-test", "https://immich.example.ts.net", uploadSvc),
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

	// Login returns Bearer sessionToken + CSRF token and must not set cookies.
	loginBody := `{"username":"admin","password":"super-secret"}`
	resp, err = http.Post(ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(loginBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: status=%d err=%v", resp.StatusCode, err)
	}
	var loginResp struct {
		CSRFToken    string `json:"csrfToken"`
		SessionToken string `json:"sessionToken"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&loginResp); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(resp.Cookies()) != 0 {
		t.Fatalf("login must not set cookies, got %+v", resp.Cookies())
	}
	if loginResp.SessionToken == "" || loginResp.CSRFToken == "" {
		t.Fatalf("expected sessionToken and CSRF token")
	}
	authHeader := "Bearer " + loginResp.SessionToken

	// Legacy cookie auth must be ignored.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/photos", nil)
	req.AddCookie(&http.Cookie{Name: "pv_session", Value: loginResp.SessionToken})
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 when presenting only a cookie, got %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// State-changing request without CSRF token must be rejected with 403.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/gallery/scan", nil)
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF token, got %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// Manual photo uploaded outside app is discoverable via /api/v1/photos.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/photos", nil)
	req.Header.Set("Authorization", authHeader)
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

	// Folders-only mode with limit=1000 returns only folders and omits photos.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/photos?limit=1000&foldersOnly=true", nil)
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("foldersOnly list failed: %d err=%v", resp.StatusCode, err)
	}
	var folderResp struct {
		Photos  []json.RawMessage `json:"photos"`
		Folders []string          `json:"folders"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&folderResp); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(folderResp.Photos) != 0 {
		t.Fatalf("expected empty photos in foldersOnly mode, got %d", len(folderResp.Photos))
	}
	if len(folderResp.Folders) != 1 || folderResp.Folders[0] != "manual/" {
		t.Fatalf("expected folders [manual/], got %+v", folderResp.Folders)
	}

	// limit > 1000 is rejected.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/photos?limit=1001", nil)
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for limit=1001, got %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// Presigned download works.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/photos/"+listResp.Photos[0].PhotoID+"/download", nil)
	req.Header.Set("Authorization", authHeader)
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
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create batch failed: %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// Gallery scan endpoint with CSRF succeeds (202 Accepted).
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/gallery/scan", nil)
	req.Header.Set(middleware.CSRFHeaderName, loginResp.CSRFToken)
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("gallery scan failed: %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// Meta endpoint returns non-secret policy limits and version.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/meta", nil)
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("meta failed: %d err=%v", resp.StatusCode, err)
	}
	var metaResp struct {
		Version         string `json:"version"`
		ImmichPublicURL string `json:"immichPublicUrl"`
		MaxBatchSize    int    `json:"maxBatchSize"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&metaResp); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if metaResp.Version != "1.2.3-test" || metaResp.ImmichPublicURL != "https://immich.example.ts.net" || metaResp.MaxBatchSize != 10 {
		t.Fatalf("unexpected meta response: %+v", metaResp)
	}

	// Storage usage includes pendingUploadCount.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/storage/usage", nil)
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("storage usage failed: %d err=%v", resp.StatusCode, err)
	}
	var usageResp struct {
		PendingUploadCount int64 `json:"pendingUploadCount"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&usageResp); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if usageResp.PendingUploadCount != 1 {
		t.Fatalf("expected 1 pending upload, got %d", usageResp.PendingUploadCount)
	}

	// Photo search query filters results.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/photos?q=exist", nil)
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("search photos failed: %d err=%v", resp.StatusCode, err)
	}
	var searchResp struct {
		Photos []struct {
			Filename string `json:"filename"`
		} `json:"photos"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&searchResp); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(searchResp.Photos) != 1 || searchResp.Photos[0].Filename != "existing.jpg" {
		t.Fatalf("unexpected search results: %+v", searchResp.Photos)
	}

	// Create + refresh batch endpoint.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/uploads/batches", bytes.NewBufferString(`{"files":[{"filename":"retry.jpg","contentType":"image/jpeg","size":16}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(middleware.CSRFHeaderName, loginResp.CSRFToken)
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create batch for refresh failed: %d err=%v", resp.StatusCode, err)
	}
	var created struct {
		BatchID string `json:"batchId"`
		Files   []struct {
			UploadID string `json:"uploadId"`
		} `json:"files"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/uploads/batches/"+created.BatchID+"/refresh", bytes.NewBufferString(`{"uploadIds":["`+created.Files[0].UploadID+`"]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(middleware.CSRFHeaderName, loginResp.CSRFToken)
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh batch failed: %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// CORS preflight allows configured origin without credentials header and rejects unknown origin.
	req, _ = http.NewRequest(http.MethodOptions, ts.URL+"/api/v1/photos", nil)
	req.Header.Set("Origin", "https://app.example.ts.net")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusNoContent || resp.Header.Get("Access-Control-Allow-Origin") != "https://app.example.ts.net" {
		t.Fatalf("expected allowed CORS preflight, got status=%d header=%q err=%v", resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"), err)
	}
	if got := resp.Header.Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("expected no Access-Control-Allow-Credentials header, got %q", got)
	}
	_ = resp.Body.Close()

	req, _ = http.NewRequest(http.MethodOptions, ts.URL+"/api/v1/photos", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected rejected CORS preflight, got status=%d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// DELETE /api/v1/folders rejects empty/root/traversal paths and only deletes within prefix.
	for _, bad := range []string{"", "/", "../other"} {
		req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/folders?folder="+bad, nil)
		req.Header.Set(middleware.CSRFHeaderName, loginResp.CSRFToken)
		req.Header.Set("Authorization", authHeader)
		resp, err = http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 deleting bad folder %q, got status=%d err=%v", bad, resp.StatusCode, err)
		}
		_ = resp.Body.Close()
	}

	objStore.objects["galleries/personal/manual/a.jpg"] = []byte("a")
	objStore.objects["galleries/personal/manual/sub/b.jpg"] = []byte("b")
	objStore.objects["galleries/personal/manual2/keep.jpg"] = []byte("keep")

	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/folders?folder=manual%2F", nil)
	req.Header.Set(middleware.CSRFHeaderName, loginResp.CSRFToken)
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("delete folder failed: status=%d err=%v", resp.StatusCode, err)
	}
	var delFolderResp struct {
		OK           bool   `json:"ok"`
		Folder       string `json:"folder"`
		DeletedCount int    `json:"deletedCount"`
		FailedCount  int    `json:"failedCount"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&delFolderResp); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if !delFolderResp.OK || delFolderResp.Folder != "manual/" || delFolderResp.DeletedCount != 3 || delFolderResp.FailedCount != 0 {
		t.Fatalf("unexpected delete folder response: %+v", delFolderResp)
	}
	if _, stillExists := objStore.objects["galleries/personal/manual2/keep.jpg"]; !stillExists {
		t.Fatalf("sibling prefix manual2/keep.jpg must not be deleted when deleting manual/")
	}

	// Logout revokes the Bearer token immediately and does not emit cookies.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/logout", nil)
	req.Header.Set("Authorization", authHeader)
	req.Header.Set(middleware.CSRFHeaderName, loginResp.CSRFToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("logout failed: %d err=%v", resp.StatusCode, err)
	}
	if len(resp.Cookies()) != 0 {
		t.Fatalf("logout must not set cookies, got %+v", resp.Cookies())
	}
	_ = resp.Body.Close()

	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/auth/session", nil)
	req.Header.Set("Authorization", authHeader)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// SPA fallback serves index.html; unknown /api/ returns JSON 404; missing asset with ext returns 404.
	resp, err = http.Get(ts.URL + "/upload")
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("SPA fallback failed: status=%d ct=%q err=%v", resp.StatusCode, resp.Header.Get("Content-Type"), err)
	}
	_ = resp.Body.Close()

	resp, err = http.Get(ts.URL + "/api/v1/does-not-exist")
	if err != nil || resp.StatusCode != http.StatusNotFound || !strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("expected JSON 404 for unknown API route, got status=%d ct=%q err=%v", resp.StatusCode, resp.Header.Get("Content-Type"), err)
	}
	_ = resp.Body.Close()

	resp, err = http.Get(ts.URL + "/missing.js")
	if err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for missing asset, got %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()
}

func TestWildcardCORSAndHTTPCSP(t *testing.T) {
	h := middleware.SecurityHeaders(middleware.CORS([]string{"*"})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	ts := httptest.NewServer(h)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodOptions, ts.URL+"/api/v1/photos", nil)
	req.Header.Set("Origin", "http://192.168.1.50:5173")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 preflight, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("expected wildcard ACAO header, got %q", got)
	}
	if got := resp.Header.Get("Content-Security-Policy"); !strings.Contains(got, "connect-src 'self' http: https:") {
		t.Fatalf("expected CSP connect-src to allow http: and https:, got %q", got)
	}
}
