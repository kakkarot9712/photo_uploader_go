package handler

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"photo-vault/internal/gallery"
)

// ImmichQueuesProvider fetches live read-only Immich queue statistics.
type ImmichQueuesProvider interface {
	GetQueueStatuses(ctx context.Context) (*gallery.ImmichQueuesSnapshot, error)
}

// GalleryHandler exposes manual gallery scan triggering, cache warming, and synchronization status.
type GalleryHandler struct {
	worker *gallery.Worker
	warmer *gallery.CacheWarmer
	queues ImmichQueuesProvider
	logger *slog.Logger

	queuesMu       sync.Mutex
	cachedQueues   *gallery.ImmichQueuesSnapshot
	cachedQueuesAt time.Time
}

// NewGalleryHandler constructs a GalleryHandler.
func NewGalleryHandler(worker *gallery.Worker, logger *slog.Logger) *GalleryHandler {
	return &GalleryHandler{worker: worker, logger: logger}
}

// SetCacheWarmer attaches the rclone VFS cache warmer for manual cache generation.
func (h *GalleryHandler) SetCacheWarmer(warmer *gallery.CacheWarmer) {
	h.warmer = warmer
}

// SetQueuesProvider attaches the read-only Immich queue status provider for debug monitoring.
func (h *GalleryHandler) SetQueuesProvider(provider ImmichQueuesProvider) {
	h.queues = provider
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

// Queues handles GET /api/v1/gallery/queues (cached briefly for 2s to avoid hammering Immich).
func (h *GalleryHandler) Queues(w http.ResponseWriter, r *http.Request) {
	if h.queues == nil {
		writeJSON(w, http.StatusOK, gallery.ImmichQueuesSnapshot{
			Supported: false,
			CheckedAt: time.Now().UTC(),
		})
		return
	}
	h.queuesMu.Lock()
	if h.cachedQueues != nil && time.Since(h.cachedQueuesAt) < 2*time.Second {
		cp := *h.cachedQueues
		h.queuesMu.Unlock()
		writeJSON(w, http.StatusOK, cp)
		return
	}
	h.queuesMu.Unlock()

	snap, err := h.queues.GetQueueStatuses(r.Context())
	if err != nil {
		h.logger.Warn("immich queue status check failed", slog.String("error", err.Error()))
		writeError(w, http.StatusBadGateway, "immich_unavailable", "failed to query Immich queue status")
		return
	}
	h.queuesMu.Lock()
	cp := *snap
	h.cachedQueues = &cp
	h.cachedQueuesAt = time.Now()
	h.queuesMu.Unlock()

	writeJSON(w, http.StatusOK, snap)
}
