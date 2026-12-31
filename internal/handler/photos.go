package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"photo-vault/internal/storage"
	"photo-vault/internal/upload"
)

// PhotoHandler manages listing, metadata, presigned download, and deletion of photos in R2.
type PhotoHandler struct {
	objectStore storage.Store
	uploadSvc   *upload.Service
	gallery     upload.GalleryScheduler
	presignTTL  time.Duration
	logger      *slog.Logger
}

// NewPhotoHandler constructs a PhotoHandler.
func NewPhotoHandler(
	objStore storage.Store,
	uploadSvc *upload.Service,
	gal upload.GalleryScheduler,
	presignTTL time.Duration,
	logger *slog.Logger,
) *PhotoHandler {
	return &PhotoHandler{
		objectStore: objStore,
		uploadSvc:   uploadSvc,
		gallery:     gal,
		presignTTL:  presignTTL,
		logger:      logger,
	}
}

type photoView struct {
	PhotoID      string    `json:"photoId"`
	ObjectKey    string    `json:"objectKey"`
	Filename     string    `json:"filename"`
	Size         int64     `json:"size"`
	ETag         string    `json:"etag,omitempty"`
	ContentType  string    `json:"contentType,omitempty"`
	LastModified time.Time `json:"lastModified"`
}

type listPhotosResponse struct {
	Photos                []photoView `json:"photos"`
	Folders               []string    `json:"folders,omitempty"`
	Folder                string      `json:"folder,omitempty"`
	NextContinuationToken string      `json:"nextContinuationToken,omitempty"`
	HasMore               bool        `json:"hasMore"`
}

// List handles GET /api/v1/photos?limit=50&cursor=<token>&folder=<rel>&delimiter=true&foldersOnly=true&q=<query>.
func (h *PhotoHandler) List(w http.ResponseWriter, r *http.Request) {
	limit := int32(50)
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 1000 {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be an integer between 1 and 1000")
			return
		}
		limit = int32(n)
	}
	cursor := r.URL.Query().Get("cursor")
	rawFolder := r.URL.Query().Get("folder")
	useDelimiter := r.URL.Query().Get("delimiter") == "true"
	foldersOnly := r.URL.Query().Get("foldersOnly") == "true"
	if foldersOnly {
		useDelimiter = true
	}
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))

	normFolder, err := storage.NormalizeRelativePrefix(rawFolder)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_folder", "invalid folder path")
		return
	}

	prefixLister, hasPrefixLister := h.objectStore.(storage.PrefixLister)
	listOnce := func(tok string, maxKeys int32, delim bool) (*storage.ListPage, error) {
		if hasPrefixLister && (normFolder != "" || delim) {
			return prefixLister.ListPrefix(r.Context(), normFolder, tok, maxKeys, delim)
		}
		return h.objectStore.ListObjects(r.Context(), tok, maxKeys)
	}

	if foldersOnly || query == "" {
		page, err := listOnce(cursor, limit, useDelimiter)
		if err != nil {
			h.logger.Error("list photos failed", slog.String("error", err.Error()))
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to list photos")
			return
		}
		photos := []photoView{}
		if !foldersOnly {
			photos = h.toPhotoViews(page.Objects, normFolder, hasPrefixLister)
		}
		folders := page.CommonPrefixes
		if foldersOnly && !hasPrefixLister {
			seen := make(map[string]struct{})
			folders = nil
			for _, obj := range page.Objects {
				rel := strings.TrimPrefix(obj.Key, h.objectStore.Prefix())
				if normFolder != "" && !strings.HasPrefix(rel, normFolder) {
					continue
				}
				sub := strings.TrimPrefix(rel, normFolder)
				if idx := strings.IndexByte(sub, '/'); idx > 0 {
					f := normFolder + sub[:idx+1]
					if _, ok := seen[f]; !ok {
						seen[f] = struct{}{}
						folders = append(folders, f)
					}
				}
			}
		}
		writeJSON(w, http.StatusOK, listPhotosResponse{
			Photos:                photos,
			Folders:               folders,
			Folder:                normFolder,
			NextContinuationToken: page.NextContinuationToken,
			HasMore:               page.IsTruncated,
		})
		return
	}

	const maxScannedObjects = 5000
	var (
		matched     []photoView
		folders     []string
		tok         = cursor
		scanned     int
		hasMore     bool
		nextCursor  string
		seenFolders = make(map[string]struct{})
	)
	for len(matched) < int(limit) && scanned < maxScannedObjects {
		page, err := listOnce(tok, 200, false)
		if err != nil {
			h.logger.Error("search photos failed", slog.String("error", err.Error()))
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to search photos")
			return
		}
		scanned += len(page.Objects)
		for _, obj := range page.Objects {
			rel := strings.TrimPrefix(obj.Key, h.objectStore.Prefix())
			if normFolder != "" && !strings.HasPrefix(rel, normFolder) {
				continue
			}
			fname := path.Base(obj.Key)
			if strings.Contains(strings.ToLower(fname), query) || strings.Contains(strings.ToLower(rel), query) {
				photoID, encErr := storage.EncodePhotoID(h.objectStore.Prefix(), obj.Key)
				if encErr != nil {
					continue
				}
				matched = append(matched, photoView{
					PhotoID:      photoID,
					ObjectKey:    obj.Key,
					Filename:     fname,
					Size:         obj.Size,
					ETag:         obj.ETag,
					ContentType:  obj.ContentType,
					LastModified: obj.LastModified,
				})
				if len(matched) >= int(limit) {
					break
				}
			}
			if useDelimiter {
				sub := strings.TrimPrefix(rel, normFolder)
				if idx := strings.IndexByte(sub, '/'); idx > 0 {
					f := normFolder + sub[:idx+1]
					if _, ok := seenFolders[f]; !ok {
						seenFolders[f] = struct{}{}
						folders = append(folders, f)
					}
				}
			}
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			hasMore = false
			nextCursor = ""
			break
		}
		tok = page.NextContinuationToken
		hasMore = true
		nextCursor = tok
	}

	if matched == nil {
		matched = []photoView{}
	}
	writeJSON(w, http.StatusOK, listPhotosResponse{
		Photos:                matched,
		Folders:               folders,
		Folder:                normFolder,
		NextContinuationToken: nextCursor,
		HasMore:               hasMore,
	})
}

func (h *PhotoHandler) toPhotoViews(objs []storage.ObjectInfo, normFolder string, hasPrefixLister bool) []photoView {
	photos := make([]photoView, 0, len(objs))
	for _, obj := range objs {
		if !hasPrefixLister && normFolder != "" {
			rel := strings.TrimPrefix(obj.Key, h.objectStore.Prefix())
			if !strings.HasPrefix(rel, normFolder) {
				continue
			}
		}
		photoID, err := storage.EncodePhotoID(h.objectStore.Prefix(), obj.Key)
		if err != nil {
			continue
		}
		photos = append(photos, photoView{
			PhotoID:      photoID,
			ObjectKey:    obj.Key,
			Filename:     path.Base(obj.Key),
			Size:         obj.Size,
			ETag:         obj.ETag,
			ContentType:  obj.ContentType,
			LastModified: obj.LastModified,
		})
	}
	return photos
}

// Get handles GET /api/v1/photos/{photoId}.
func (h *PhotoHandler) Get(w http.ResponseWriter, r *http.Request) {
	key, err := storage.DecodePhotoID(h.objectStore.Prefix(), r.PathValue("photoId"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_photo_id", "invalid photo identifier")
		return
	}
	info, err := h.objectStore.HeadObject(r.Context(), key)
	if errors.Is(err, storage.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "photo not found")
		return
	}
	if err != nil {
		h.logger.Error("get photo metadata failed", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to retrieve photo metadata")
		return
	}
	writeJSON(w, http.StatusOK, photoView{
		PhotoID:      r.PathValue("photoId"),
		ObjectKey:    info.Key,
		Filename:     path.Base(info.Key),
		Size:         info.Size,
		ETag:         info.ETag,
		ContentType:  info.ContentType,
		LastModified: info.LastModified,
	})
}

// Download handles GET /api/v1/photos/{photoId}/download.
func (h *PhotoHandler) Download(w http.ResponseWriter, r *http.Request) {
	photoID := r.PathValue("photoId")
	key, err := storage.DecodePhotoID(h.objectStore.Prefix(), photoID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_photo_id", "invalid photo identifier")
		return
	}
	if _, err := h.objectStore.HeadObject(r.Context(), key); errors.Is(err, storage.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "photo not found")
		return
	} else if err != nil {
		h.logger.Error("download head object failed", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to verify photo")
		return
	}

	signed, err := h.objectStore.PresignGet(r.Context(), key, path.Base(key), h.presignTTL)
	if err != nil {
		h.logger.Error("presign download failed", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to generate download URL")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"photoId":     photoID,
		"downloadUrl": signed.URL,
		"method":      signed.Method,
		"expiresAt":   signed.ExpiresAt,
	})
}

// Delete handles DELETE /api/v1/photos/{photoId}.
func (h *PhotoHandler) Delete(w http.ResponseWriter, r *http.Request) {
	photoID := r.PathValue("photoId")
	key, err := storage.DecodePhotoID(h.objectStore.Prefix(), photoID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_photo_id", "invalid photo identifier")
		return
	}
	if _, err := h.objectStore.HeadObject(r.Context(), key); errors.Is(err, storage.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "photo not found")
		return
	} else if err != nil {
		h.logger.Error("delete head object failed", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to verify photo before deletion")
		return
	}

	if err := h.objectStore.DeleteObject(r.Context(), key); err != nil {
		h.logger.Error("delete photo failed", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to delete photo")
		return
	}

	h.uploadSvc.InvalidateUsageCache()
	syncScheduled := false
	syncErr := ""
	if h.gallery != nil {
		if err := h.gallery.RequestSync(r.Context(), "delete", []string{key}); err != nil {
			syncErr = "failed to schedule gallery refresh"
			h.logger.Error("failed to schedule gallery sync after deletion", slog.String("error", err.Error()))
		} else {
			syncScheduled = true
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"photoId":              photoID,
		"gallerySyncScheduled": syncScheduled,
		"gallerySyncError":     syncErr,
	})
}

// DeleteFolder handles DELETE /api/v1/folders?folder=<relPrefix>.
// It strictly validates the relative prefix (rejecting root/empty/traversal paths),
// deletes all objects strictly contained under that prefix in R2, invalidates usage
// cache, and schedules a single debounced Immich gallery refresh.
func (h *PhotoHandler) DeleteFolder(w http.ResponseWriter, r *http.Request) {
	rawFolder := strings.TrimSpace(r.URL.Query().Get("folder"))
	if rawFolder == "" {
		writeError(w, http.StatusBadRequest, "invalid_folder", "folder path is required")
		return
	}
	normFolder, err := storage.NormalizeRelativePrefix(rawFolder)
	if err != nil || normFolder == "" {
		writeError(w, http.StatusBadRequest, "invalid_folder", "invalid or root folder path")
		return
	}

	prefix := h.objectStore.Prefix()
	fullPrefix := prefix + normFolder
	prefixLister, hasPrefixLister := h.objectStore.(storage.PrefixLister)

	const maxDeletePerRequest = 5000
	var (
		keysToDelete []string
		cursor       string
		hasMore      bool
	)
	for len(keysToDelete) < maxDeletePerRequest {
		var (
			page *storage.ListPage
			err  error
		)
		if hasPrefixLister {
			page, err = prefixLister.ListPrefix(r.Context(), normFolder, cursor, 1000, false)
		} else {
			page, err = h.objectStore.ListObjects(r.Context(), cursor, 1000)
		}
		if err != nil {
			h.logger.Error("list folder objects for delete failed", slog.String("folder", normFolder), slog.String("error", err.Error()))
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to list folder contents")
			return
		}
		for _, obj := range page.Objects {
			if err := storage.ValidateKey(prefix, obj.Key); err != nil {
				continue
			}
			if !strings.HasPrefix(obj.Key, fullPrefix) {
				continue
			}
			keysToDelete = append(keysToDelete, obj.Key)
			if len(keysToDelete) >= maxDeletePerRequest {
				hasMore = true
				break
			}
		}
		if hasMore || !page.IsTruncated || page.NextContinuationToken == "" {
			break
		}
		cursor = page.NextContinuationToken
	}

	var (
		deletedKeys []string
		failedCount int
	)
	validKeys := make([]string, 0, len(keysToDelete))
	for _, key := range keysToDelete {
		if err := storage.ValidateKey(prefix, key); err != nil || !strings.HasPrefix(key, fullPrefix) {
			failedCount++
			continue
		}
		validKeys = append(validKeys, key)
	}

	if batchDel, ok := h.objectStore.(storage.BatchDeleter); ok && len(validKeys) > 0 {
		del, batchFailed, delErr := batchDel.DeleteObjects(r.Context(), validKeys)
		deletedKeys = append(deletedKeys, del...)
		failedCount += batchFailed
		if delErr != nil {
			h.logger.Error("batch delete objects inside folder failed",
				slog.String("folder", normFolder),
				slog.Int("deleted_so_far", len(deletedKeys)),
				slog.String("error", delErr.Error()),
			)
		}
	} else {
		for _, key := range validKeys {
			if err := h.objectStore.DeleteObject(r.Context(), key); err != nil {
				failedCount++
				h.logger.Warn("failed to delete object inside folder",
					slog.String("folder", normFolder),
					slog.String("error", err.Error()),
				)
				continue
			}
			deletedKeys = append(deletedKeys, key)
		}
	}

	syncScheduled := false
	syncErr := ""
	if len(deletedKeys) > 0 {
		h.uploadSvc.InvalidateUsageCache()
		if h.gallery != nil {
			syncCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := h.gallery.RequestSync(syncCtx, "delete", deletedKeys); err != nil {
				syncErr = "failed to schedule gallery refresh"
				h.logger.Error("failed to schedule gallery sync after folder deletion", slog.String("error", err.Error()))
			} else {
				syncScheduled = true
			}
			cancel()
		}
	}

	h.logger.Info("deleted folder from storage",
		slog.String("folder", normFolder),
		slog.Int("deleted_count", len(deletedKeys)),
		slog.Int("failed_count", failedCount),
		slog.Bool("has_more", hasMore),
	)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   failedCount == 0,
		"folder":               normFolder,
		"deletedCount":         len(deletedKeys),
		"failedCount":          failedCount,
		"hasMore":              hasMore,
		"gallerySyncScheduled": syncScheduled,
		"gallerySyncError":     syncErr,
	})
}
