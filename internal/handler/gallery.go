package handler

import (
	"log/slog"
	"net/http"

	"photo-vault/internal/gallery"
)

// GalleryHandler exposes manual gallery scan triggering, cache warming, and synchronization status.
type GalleryHandler struct {
	worker *gallery.Worker
	warmer *gallery.CacheWarmer
	logger *slog.Logger
}

// NewGalleryHandler constructs a GalleryHandler.
func NewGalleryHandler(worker *gallery.Worker, logger *slog.Logger) *GalleryHandler {
	return &GalleryHandler{worker: worker, logger: logger}
}

// SetCacheWarmer attaches the rclone VFS cache warmer for manual cache generation.
func (h *GalleryHandler) SetCacheWarmer(warmer *gallery.CacheWarmer) {
	h.warmer = warmer
}

// WarmCache handles POST /api/v1/gallery/cache/warm.
func (h *GalleryHandler) WarmCache(w http.ResponseWriter, _ *http.Request) {
	if h.warmer == nil {
		writeError(w, http.StatusServiceUnavailable, "cache_warmer_unavailable", "rclone cache warmer is not configured")
		return
	}
	started, status := h.warmer.Trigger()
	writeJSON(w, http.StatusAccepted, map[string]any{
		"started": started,
		"status":  status,
	})
}

// Scan handles POST /api/v1/gallery/scan.
func (h *GalleryHandler) Scan(w http.ResponseWriter, r *http.Request) {
	if err := h.worker.TriggerNow(r.Context(), "manual"); err != nil {
		h.logger.Error("manual gallery scan trigger failed", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to queue gallery scan")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"queued": true,
		"status": h.worker.Status(),
	})
}

// Status handles GET /api/v1/gallery/status.
func (h *GalleryHandler) Status(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.worker.Status())
}
