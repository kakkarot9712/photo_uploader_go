package handler

import (
	"net/http"

	"photo-vault/internal/upload"
)

// MetaHandler serves non-secret application metadata and upload policy limits.
type MetaHandler struct {
	version         string
	immichPublicURL string
	uploadSvc       *upload.Service
}

// NewMetaHandler constructs a MetaHandler.
func NewMetaHandler(version, immichPublicURL string, uploadSvc *upload.Service) *MetaHandler {
	if version == "" {
		version = "dev"
	}
	return &MetaHandler{
		version:         version,
		immichPublicURL: immichPublicURL,
		uploadSvc:       uploadSvc,
	}
}

type metaResponse struct {
	Version                   string   `json:"version"`
	ImmichPublicURL           string   `json:"immichPublicUrl,omitempty"`
	MaxUploadSizeBytes        int64    `json:"maxUploadSizeBytes"`
	MaxBatchSize              int      `json:"maxBatchSize"`
	MaxStorageBytes           int64    `json:"maxStorageBytes"`
	AllowedMIMETypes          []string `json:"allowedMimeTypes"`
	PresignedURLTTLSecs       int64    `json:"presignedUrlTtlSeconds"`
	LocalStagingEnabled       bool     `json:"localStagingEnabled"`
	LocalStagingMaxConcurrent int      `json:"localStagingMaxConcurrent,omitempty"`
}

// Get handles GET /api/v1/meta.
func (h *MetaHandler) Get(w http.ResponseWriter, _ *http.Request) {
	policy := h.uploadSvc.Policy()
	writeJSON(w, http.StatusOK, metaResponse{
		Version:                   h.version,
		ImmichPublicURL:           h.immichPublicURL,
		MaxUploadSizeBytes:        policy.MaxUploadSizeBytes,
		MaxBatchSize:              policy.MaxBatchSize,
		MaxStorageBytes:           policy.MaxStorageBytes,
		AllowedMIMETypes:          policy.AllowedMIMETypes,
		PresignedURLTTLSecs:       int64(policy.PresignedURLTTL.Seconds()),
		LocalStagingEnabled:       h.uploadSvc.LocalStagingEnabled(),
		LocalStagingMaxConcurrent: h.uploadSvc.LocalStagingMaxConcurrent(),
	})
}
