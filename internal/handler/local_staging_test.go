package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"photo-vault/internal/auth"
	"photo-vault/internal/handler"
	"photo-vault/internal/middleware"
	"photo-vault/internal/server"
	"photo-vault/internal/staging"
	"photo-vault/internal/store"
	"photo-vault/internal/upload"
)

func TestLocalStagingEndpointsAndStreamingBodyLimit(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	hash, err := auth.HashPassword("supersecretpass")
	if err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(st, "admin", hash, strings.Repeat("k", 32), time.Hour)
	fs := &fakeStorage{objects: make(map[string][]byte)}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	root := t.TempDir()
	mgr, err := staging.NewManager(staging.Config{
		StagingPath:      filepath.Join(root, "staging"),
		TempPath:         filepath.Join(root, "tmp"),
		MaxSizeBytes:     20 * 1024 * 1024,
		MinFreeBytes:     0,
		MaxFileSizeBytes: 10 * 1024 * 1024,
		MaxConcurrent:    2,
		Logger:           logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.EnsureDirs(); err != nil {
		t.Fatal(err)
	}

	uploadSvc := upload.NewService(st, fs, nil, logger, upload.Config{
		MaxUploadSizeBytes: 10 * 1024 * 1024,
		MaxBatchSize:       10,
		MaxStorageBytes:    50 * 1024 * 1024,
		PresignedURLTTL:    10 * time.Minute,
		AllowedMIMETypes:   []string{"image/jpeg"},
	})
	uploadSvc.SetLocalStaging(mgr, nil)

	h := server.NewHandler(server.Dependencies{
		Logger:  logger,
		AuthSvc: authSvc,
		Auth:    handler.NewAuthHandler(authSvc, auth.NewLoginRateLimiter(5, time.Minute), false, logger),
		Uploads: handler.NewUploadHandler(uploadSvc, logger),
		Photos:  handler.NewPhotoHandler(fs, uploadSvc, nil, 10*time.Minute, logger),
		Storage: handler.NewStorageHandler(uploadSvc, logger),
		Gallery: handler.NewGalleryHandler(nil, logger),
		Meta:    handler.NewMetaHandler("test", "", uploadSvc),
		Health:  handler.NewHealthHandler(func(context.Context) error { return nil }, func(context.Context) error { return nil }, time.Minute),
	})

	// Login to obtain bearer token + CSRF.
	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"username":"admin","password":"supersecretpass"}`))
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		SessionToken string `json:"sessionToken"`
		CSRFToken    string `json:"csrfToken"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginResp); err != nil {
		t.Fatal(err)
	}

	// Verify GET /api/v1/meta reports localStagingEnabled=true.
	metaReq := httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil)
	metaReq.Header.Set("Authorization", "Bearer "+loginResp.SessionToken)
	metaRec := httptest.NewRecorder()
	h.ServeHTTP(metaRec, metaReq)
	if metaRec.Code != http.StatusOK || !strings.Contains(metaRec.Body.String(), `"localStagingEnabled":true`) {
		t.Fatalf("expected localStagingEnabled:true in meta, got %d %s", metaRec.Code, metaRec.Body.String())
	}

	// Create a >1 MiB valid JPEG to confirm PUT .../content bypasses the 1 MiB JSON body limit.
	largeJPEG := make([]byte, 1500*1024)
	copy(largeJPEG, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'})

	batchBody, _ := json.Marshal(map[string]any{
		"uploadMode": "local",
		"files": []map[string]any{
			{"filename": "large.jpg", "contentType": "image/jpeg", "size": len(largeJPEG)},
		},
	})
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/uploads/batches", bytes.NewReader(batchBody))
	createReq.Header.Set("Authorization", "Bearer "+loginResp.SessionToken)
	createReq.Header.Set(middleware.CSRFHeaderName, loginResp.CSRFToken)
	createReq.Header.Set("Content-Type", "application/json")
	createRec := httptest.NewRecorder()
	h.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create local batch failed: %d %s", createRec.Code, createRec.Body.String())
	}
	var created upload.CreateBatchResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	localURL := created.Files[0].LocalUploadURL

	// Missing CSRF token must be rejected.
	noCSRF := httptest.NewRequest(http.MethodPut, localURL, bytes.NewReader(largeJPEG))
	noCSRF.Header.Set("Authorization", "Bearer "+loginResp.SessionToken)
	noCSRF.Header.Set("Content-Type", "image/jpeg")
	noCSRFRec := httptest.NewRecorder()
	h.ServeHTTP(noCSRFRec, noCSRF)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF, got %d", noCSRFRec.Code)
	}

	// Stream upload >1 MiB with valid CSRF -> 202 Accepted STAGED_LOCALLY.
	putReq := httptest.NewRequest(http.MethodPut, localURL, bytes.NewReader(largeJPEG))
	putReq.Header.Set("Authorization", "Bearer "+loginResp.SessionToken)
	putReq.Header.Set(middleware.CSRFHeaderName, loginResp.CSRFToken)
	putReq.Header.Set("Content-Type", "image/jpeg")
	putRec := httptest.NewRecorder()
	h.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusAccepted {
		t.Fatalf("stream upload failed: %d %s", putRec.Code, putRec.Body.String())
	}
	if !strings.Contains(putRec.Body.String(), `"lifecycleState":"STAGED_LOCALLY"`) {
		t.Fatalf("expected STAGED_LOCALLY, got %s", putRec.Body.String())
	}

	// Verify GET /api/v1/storage/staging requires auth and returns expected JSON.
	unauthStaging := httptest.NewRequest(http.MethodGet, "/api/v1/storage/staging", nil)
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauthStaging)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated staging stats, got %d", unauthRec.Code)
	}

	statsReq := httptest.NewRequest(http.MethodGet, "/api/v1/storage/staging", nil)
	statsReq.Header.Set("Authorization", "Bearer "+loginResp.SessionToken)
	statsRec := httptest.NewRecorder()
	h.ServeHTTP(statsRec, statsReq)
	if statsRec.Code != http.StatusOK {
		t.Fatalf("staging stats failed: %d %s", statsRec.Code, statsRec.Body.String())
	}
	var statsResp upload.StagingStatusResponse
	if err := json.Unmarshal(statsRec.Body.Bytes(), &statsResp); err != nil {
		t.Fatal(err)
	}
	if !statsResp.Enabled || !statsResp.Staging.Healthy || statsResp.Staging.PendingFiles != 1 || statsResp.Staging.UsedBytes != int64(len(largeJPEG)) {
		t.Fatalf("unexpected staging stats response: %+v", statsResp)
	}
	if statsResp.Memory == nil {
		t.Fatalf("expected memory snapshot in staging stats response")
	}

	// Verify POST /api/v1/storage/memory/flush requires CSRF and returns fresh snapshot.
	noCSRF = httptest.NewRequest(http.MethodPost, "/api/v1/storage/memory/flush", bytes.NewReader([]byte(`{}`)))
	noCSRF.Header.Set("Authorization", "Bearer "+loginResp.SessionToken)
	noCSRF.Header.Set("Content-Type", "application/json")
	noCSRFRec = httptest.NewRecorder()
	h.ServeHTTP(noCSRFRec, noCSRF)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 missing CSRF on memory flush, got %d", noCSRFRec.Code)
	}

	flushReq := httptest.NewRequest(http.MethodPost, "/api/v1/storage/memory/flush", bytes.NewReader([]byte(`{"clearRcloneCache":false}`)))
	flushReq.Header.Set("Authorization", "Bearer "+loginResp.SessionToken)
	flushReq.Header.Set(middleware.CSRFHeaderName, loginResp.CSRFToken)
	flushReq.Header.Set("Content-Type", "application/json")
	flushRec := httptest.NewRecorder()
	h.ServeHTTP(flushRec, flushReq)
	if flushRec.Code != http.StatusOK {
		t.Fatalf("memory flush failed: %d %s", flushRec.Code, flushRec.Body.String())
	}
	var flushResp upload.MemoryFlushResponse
	if err := json.Unmarshal(flushRec.Body.Bytes(), &flushResp); err != nil {
		t.Fatal(err)
	}
	if !flushResp.OK || flushResp.Memory == nil {
		t.Fatalf("unexpected memory flush response: %+v", flushResp)
	}

	// Verify POST /api/v1/storage/staging/flush requires CSRF and returns 200 JSON.
	flushStageNoCSRF := httptest.NewRequest(http.MethodPost, "/api/v1/storage/staging/flush", nil)
	flushStageNoCSRF.Header.Set("Authorization", "Bearer "+loginResp.SessionToken)
	flushStageNoCSRFRec := httptest.NewRecorder()
	h.ServeHTTP(flushStageNoCSRFRec, flushStageNoCSRF)
	if flushStageNoCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 missing CSRF on staging flush, got %d", flushStageNoCSRFRec.Code)
	}
}
