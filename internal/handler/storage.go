package handler

import (
	"errors"
	"log/slog"
	"net/http"

	"photo-vault/internal/upload"
)

// StorageHandler serves storage quota and usage statistics.
type StorageHandler struct {
	uploadSvc *upload.Service
	logger    *slog.Logger
}

// NewStorageHandler constructs a StorageHandler.
func NewStorageHandler(uploadSvc *upload.Service, logger *slog.Logger) *StorageHandler {
	return &StorageHandler{uploadSvc: uploadSvc, logger: logger}
}

// Usage handles GET /api/v1/storage/usage?refresh=true.
func (h *StorageHandler) Usage(w http.ResponseWriter, r *http.Request) {
	forceRefresh := r.URL.Query().Get("refresh") == "true"
	report, err := h.uploadSvc.GetUsage(r.Context(), forceRefresh)
	if err != nil {
		h.logger.Error("storage usage calculation failed", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to calculate storage usage")
		return
	}
	writeJSON(w, http.StatusOK, report)
}

type flushMemoryRequest struct {
	ClearRcloneCache bool `json:"clearRcloneCache,omitempty"`
}

// FlushMemory handles POST /api/v1/storage/memory/flush.
func (h *StorageHandler) FlushMemory(w http.ResponseWriter, r *http.Request) {
	var req flushMemoryRequest
	if err := decodeJSON(r, &req, true); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid memory flush request body")
		return
	}
	resp := h.uploadSvc.FlushMemory(r.Context(), req.ClearRcloneCache)
	writeJSON(w, http.StatusOK, resp)
}

// FlushStaging handles POST /api/v1/storage/staging/flush.
func (h *StorageHandler) FlushStaging(w http.ResponseWriter, r *http.Request) {
	resp, err := h.uploadSvc.FlushStaging(r.Context())
	if err != nil {
		var valErr *upload.ValidationError
		if errors.As(err, &valErr) {
			writeError(w, http.StatusBadRequest, "staging_disabled", valErr.Message)
			return
		}
		h.logger.Error("staging flush failed", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to flush local staging")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// Staging handles GET /api/v1/storage/staging.
func (h *StorageHandler) Staging(w http.ResponseWriter, r *http.Request) {
	report, err := h.uploadSvc.GetStagingStats(r.Context())
	if err != nil {
		h.logger.Error("staging stats calculation failed", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to read staging statistics")
		return
	}
	writeJSON(w, http.StatusOK, report)
}
