package handler

import (
	"errors"
	"log/slog"
	"net/http"

	"photo-vault/internal/store"
	"photo-vault/internal/upload"
)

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
	Files []upload.CreateFileRequest `json:"files"`
}

type completeBatchRequest struct {
	UploadIDs []string `json:"uploadIds"`
}

// CreateBatch handles POST /api/v1/uploads/batches.
func (h *UploadHandler) CreateBatch(w http.ResponseWriter, r *http.Request) {
	var req createBatchRequest
	if err := decodeJSON(r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid batch request body")
		return
	}

	resp, err := h.service.CreateBatch(r.Context(), req.Files)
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

	resp, err := h.service.CompleteBatch(r.Context(), batchID, req.UploadIDs)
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
