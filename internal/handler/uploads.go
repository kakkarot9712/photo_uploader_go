package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"photo-vault/internal/store"
	"photo-vault/internal/upload"
)

const streamingUploadReadDeadline = 15 * time.Minute

// UploadHandler serves upload batch endpoints.
type UploadHandler struct {
	service *upload.Service
	logger  *slog.Logger
}

// NewUploadHandler constructs an UploadHandler.
func NewUploadHandler(svc *upload.Service, logger *slog.Logger) *UploadHandler {
	return &UploadHandler{service: svc, logger: logger}
}

type createBatchRequest struct {
	Files      []upload.CreateFileRequest `json:"files"`
	UploadMode string                     `json:"uploadMode,omitempty"`
}

type completeBatchRequest struct {
	UploadIDs        []string `json:"uploadIds"`
	DeferGallerySync bool     `json:"deferGallerySync,omitempty"`
}

// CreateBatch handles POST /api/v1/uploads/batches.
func (h *UploadHandler) CreateBatch(w http.ResponseWriter, r *http.Request) {
	var req createBatchRequest
	if err := decodeJSON(r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid batch request body")
		return
	}

	resp, err := h.service.CreateBatchWithMode(r.Context(), req.Files, req.UploadMode)
	if err != nil {
		var valErr *upload.ValidationError
		var quotaErr *upload.QuotaExceededError
		switch {
		case errors.As(err, &valErr):
			writeError(w, http.StatusBadRequest, "validation_error", valErr.Message)
		case errors.As(err, &quotaErr):
			writeError(w, http.StatusInsufficientStorage, "quota_exceeded", quotaErr.Message)
		default:
			h.logger.Error("create batch failed", slog.String("error", err.Error()))
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to create upload batch")
		}
		return
	}

	writeJSON(w, http.StatusCreated, resp)
}

// UploadItemContent handles PUT /api/v1/uploads/batches/{batchId}/items/{uploadId}/content.
// It streams raw original bytes straight to local staging without buffering the whole file in memory.
func (h *UploadHandler) UploadItemContent(w http.ResponseWriter, r *http.Request) {
	batchID := r.PathValue("batchId")
	uploadID := r.PathValue("uploadId")
	if batchID == "" || uploadID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "batchId and uploadId are required")
		return
	}
	if !h.service.LocalStagingEnabled() {
		writeError(w, http.StatusNotFound, "staging_disabled", "local staging upload mode is not enabled")
		return
	}

	// Extend per-request read deadline for large photo uploads over slow Wi-Fi.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(streamingUploadReadDeadline))

	maxBytes := h.service.Policy().MaxUploadSizeBytes
	if maxBytes > 0 && r.Body != nil {
		// Allow declared size + 1 byte so exact overflow is detected cleanly.
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes+1)
	}

	itemView, err := h.service.StageItemContent(
		r.Context(),
		batchID,
		uploadID,
		r.Body,
		r.Header.Get("Content-Type"),
		r.ContentLength,
	)
	if err != nil {
		var valErr *upload.ValidationError
		var capErr *upload.CapacityError
		var concErr *upload.ConcurrencyError
		var confErr *upload.ConflictError
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", "upload item not found")
		case errors.As(err, &valErr):
			writeError(w, http.StatusBadRequest, "validation_error", valErr.Message)
		case errors.As(err, &capErr):
			writeError(w, http.StatusInsufficientStorage, "staging_capacity_exceeded", capErr.Message)
		case errors.As(err, &concErr):
			w.Header().Set("Retry-After", "2")
			writeError(w, http.StatusTooManyRequests, "concurrency_limit", concErr.Message)
		case errors.As(err, &confErr):
			writeError(w, http.StatusConflict, "conflict", confErr.Message)
		default:
			h.logger.Error("stage upload content failed",
				slog.String("batch_id", batchID),
				slog.String("upload_id", uploadID),
				slog.String("error", err.Error()),
			)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to stage uploaded file")
		}
		return
	}

	writeJSON(w, http.StatusAccepted, itemView)
}

// GetBatch handles GET /api/v1/uploads/batches/{batchId}.
func (h *UploadHandler) GetBatch(w http.ResponseWriter, r *http.Request) {
	batchID := r.PathValue("batchId")
	if batchID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "batchId is required")
		return
	}
	view, err := h.service.GetBatch(r.Context(), batchID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "upload batch not found")
		return
	}
	if err != nil {
		h.logger.Error("get batch failed", slog.String("batch_id", batchID), slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to retrieve upload batch")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// CompleteBatch handles POST /api/v1/uploads/batches/{batchId}/complete.
func (h *UploadHandler) CompleteBatch(w http.ResponseWriter, r *http.Request) {
	batchID := r.PathValue("batchId")
	if batchID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "batchId is required")
		return
	}
	var req completeBatchRequest
	if err := decodeJSON(r, &req, true); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid completion request body")
		return
	}

	resp, err := h.service.CompleteBatchWithOptions(r.Context(), batchID, req.UploadIDs, req.DeferGallerySync)
	if err != nil {
		var valErr *upload.ValidationError
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", "upload batch not found")
		case errors.As(err, &valErr):
			writeError(w, http.StatusBadRequest, "validation_error", valErr.Message)
		default:
			h.logger.Error("complete batch failed", slog.String("batch_id", batchID), slog.String("error", err.Error()))
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to complete upload batch")
		}
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

// RefreshBatch handles POST /api/v1/uploads/batches/{batchId}/refresh.
func (h *UploadHandler) RefreshBatch(w http.ResponseWriter, r *http.Request) {
	batchID := r.PathValue("batchId")
	if batchID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "batchId is required")
		return
	}
	var req completeBatchRequest
	if err := decodeJSON(r, &req, true); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid refresh request body")
		return
	}

	resp, err := h.service.RefreshBatch(r.Context(), batchID, req.UploadIDs)
	if err != nil {
		var valErr *upload.ValidationError
		var quotaErr *upload.QuotaExceededError
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", "upload batch not found")
		case errors.As(err, &valErr):
			writeError(w, http.StatusBadRequest, "validation_error", valErr.Message)
		case errors.As(err, &quotaErr):
			writeError(w, http.StatusInsufficientStorage, "quota_exceeded", quotaErr.Message)
		default:
			h.logger.Error("refresh batch failed", slog.String("batch_id", batchID), slog.String("error", err.Error()))
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to refresh upload batch")
		}
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

// DeleteBatch handles DELETE /api/v1/uploads/batches/{batchId}.
func (h *UploadHandler) DeleteBatch(w http.ResponseWriter, r *http.Request) {
	batchID := r.PathValue("batchId")
	if batchID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "batchId is required")
		return
	}
	err := h.service.DeleteBatch(r.Context(), batchID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "upload batch not found")
		return
	}
	if err != nil {
		h.logger.Error("delete batch failed", slog.String("batch_id", batchID), slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to delete upload batch")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
