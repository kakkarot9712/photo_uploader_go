// Package server assembles the HTTP router, middleware stack, and embedded static file handler.
package server

import (
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"

	"photo-vault/internal/auth"
	"photo-vault/internal/handler"
	"photo-vault/internal/middleware"
	"photo-vault/web"
)

const maxJSONBodyBytes = 1 << 20 // 1 MiB

// Dependencies holds the handlers and services wired into the HTTP server.
type Dependencies struct {
	Logger             *slog.Logger
	AuthSvc            *auth.Service
	CORSAllowedOrigins []string

	Auth        *handler.AuthHandler
	Uploads     *handler.UploadHandler
	Photos      *handler.PhotoHandler
	Storage     *handler.StorageHandler
	Gallery     *handler.GalleryHandler
	DashboardWS *handler.DashboardWSHandler
	Meta        *handler.MetaHandler
	Health      *handler.HealthHandler
}

// NewHandler constructs the root http.Handler with all routes and middleware applied.
func NewHandler(deps Dependencies) http.Handler {
	mux := http.NewServeMux()
	requireAuth := middleware.RequireAuth(deps.AuthSvc)

	// Health checks (lightweight, unauthenticated)
	mux.HandleFunc("GET /healthz", deps.Health.Healthz)
	mux.HandleFunc("GET /readyz", deps.Health.Readyz)

	// Authentication
	mux.HandleFunc("POST /api/v1/auth/login", deps.Auth.Login)
	mux.HandleFunc("GET /api/v1/auth/session", deps.Auth.Session)
	mux.Handle("POST /api/v1/auth/logout", requireAuth(http.HandlerFunc(deps.Auth.Logout)))

	// Upload management (authenticated + CSRF on state-changing routes)
	mux.Handle("POST /api/v1/uploads/batches", requireAuth(http.HandlerFunc(deps.Uploads.CreateBatch)))
	mux.Handle("GET /api/v1/uploads/batches/{batchId}", requireAuth(http.HandlerFunc(deps.Uploads.GetBatch)))
	mux.Handle("PUT /api/v1/uploads/batches/{batchId}/items/{uploadId}/content", requireAuth(http.HandlerFunc(deps.Uploads.UploadItemContent)))
	mux.Handle("POST /api/v1/uploads/batches/{batchId}/complete", requireAuth(http.HandlerFunc(deps.Uploads.CompleteBatch)))
	mux.Handle("POST /api/v1/uploads/batches/{batchId}/refresh", requireAuth(http.HandlerFunc(deps.Uploads.RefreshBatch)))
	mux.Handle("DELETE /api/v1/uploads/batches/{batchId}", requireAuth(http.HandlerFunc(deps.Uploads.DeleteBatch)))

	// Photo & folder management
	mux.Handle("GET /api/v1/photos", requireAuth(http.HandlerFunc(deps.Photos.List)))
	mux.Handle("GET /api/v1/photos/{photoId}", requireAuth(http.HandlerFunc(deps.Photos.Get)))
	mux.Handle("GET /api/v1/photos/{photoId}/download", requireAuth(http.HandlerFunc(deps.Photos.Download)))
	mux.Handle("DELETE /api/v1/photos/{photoId}", requireAuth(http.HandlerFunc(deps.Photos.Delete)))
	mux.Handle("DELETE /api/v1/folders", requireAuth(http.HandlerFunc(deps.Photos.DeleteFolder)))

	// Storage management
	mux.Handle("GET /api/v1/storage/usage", requireAuth(http.HandlerFunc(deps.Storage.Usage)))
	mux.Handle("GET /api/v1/storage/staging", requireAuth(http.HandlerFunc(deps.Storage.Staging)))
	mux.Handle("POST /api/v1/storage/staging/flush", requireAuth(http.HandlerFunc(deps.Storage.FlushStaging)))
	mux.Handle("POST /api/v1/storage/staging/verify", requireAuth(http.HandlerFunc(deps.Storage.VerifyStaging)))
	mux.Handle("POST /api/v1/storage/memory/flush", requireAuth(http.HandlerFunc(deps.Storage.FlushMemory)))

	// Gallery synchronization
	mux.Handle("POST /api/v1/gallery/scan", requireAuth(http.HandlerFunc(deps.Gallery.Scan)))
	mux.Handle("GET /api/v1/gallery/status", requireAuth(http.HandlerFunc(deps.Gallery.Status)))
	mux.Handle("GET /api/v1/gallery/queues", requireAuth(http.HandlerFunc(deps.Gallery.Queues)))
	mux.Handle("POST /api/v1/gallery/cache/warm", requireAuth(http.HandlerFunc(deps.Gallery.WarmCache)))

	// Live dashboard WebSocket stream (performs its own Bearer / subprotocol auth before upgrade)
	if deps.DashboardWS != nil {
		mux.Handle("GET /api/v1/dashboard/ws", deps.DashboardWS)
	}

	// App metadata & upload policy limits
	if deps.Meta != nil {
		mux.Handle("GET /api/v1/meta", requireAuth(http.HandlerFunc(deps.Meta.Get)))
	}

	// Unknown /api/ routes return JSON 404 rather than falling through to static HTML.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"endpoint not found"}}` + "\n"))
	})

	// Embedded static frontend files with SPA fallback (never intercepts /api/ routes).
	staticSub, err := fs.Sub(web.Files, ".")
	if err == nil {
		fileServer := http.FileServer(http.FS(staticSub))
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"endpoint not found"}}` + "\n"))
				return
			}
			cleanPath := path.Clean(r.URL.Path)
			if strings.HasSuffix(cleanPath, ".go") {
				http.NotFound(w, r)
				return
			}
			trimmed := strings.TrimPrefix(cleanPath, "/")
			if trimmed == "" {
				w.Header().Set("Cache-Control", "no-cache")
				fileServer.ServeHTTP(w, r)
				return
			}
			if info, statErr := fs.Stat(staticSub, trimmed); statErr == nil && !info.IsDir() {
				if strings.HasPrefix(trimmed, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else if trimmed == "index.html" || trimmed == "sw.js" || trimmed == "registerSW.js" || strings.HasSuffix(trimmed, ".webmanifest") {
					w.Header().Set("Cache-Control", "no-cache")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
			// SPA fallback for client-side routes (e.g. /login, /upload, /photos, /settings).
			// Missing static assets with file extensions still return 404.
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				if !strings.Contains(path.Base(cleanPath), ".") {
					indexBytes, readErr := fs.ReadFile(staticSub, "index.html")
					if readErr == nil {
						w.Header().Set("Content-Type", "text/html; charset=utf-8")
						w.Header().Set("Cache-Control", "no-cache")
						w.WriteHeader(http.StatusOK)
						if r.Method == http.MethodGet {
							_, _ = w.Write(indexBytes)
						}
						return
					}
				}
			}
			http.NotFound(w, r)
		})
	}

	var h http.Handler = mux
	h = maxJSONBodyExceptStreamingUpload(maxJSONBodyBytes)(h)
	h = middleware.CORS(deps.CORSAllowedOrigins)(h)
	h = middleware.SecurityHeaders(h)
	h = middleware.RequestLogger(deps.Logger)(h)
	h = middleware.Recoverer(deps.Logger)(h)
	return h
}

// maxJSONBodyExceptStreamingUpload applies the strict 1 MiB JSON limit to all routes
// except the streaming local-first photo upload endpoint, which enforces MAX_UPLOAD_SIZE_MB.
func maxJSONBodyExceptStreamingUpload(limit int64) func(http.Handler) http.Handler {
	wrap := middleware.MaxBodySize(limit)
	return func(next http.Handler) http.Handler {
		limited := wrap(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut &&
				strings.HasPrefix(r.URL.Path, "/api/v1/uploads/batches/") &&
				strings.HasSuffix(r.URL.Path, "/content") {
				next.ServeHTTP(w, r)
				return
			}
			limited.ServeHTTP(w, r)
		})
	}
}
