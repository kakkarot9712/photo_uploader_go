package gallery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"
)

// ImmichClient integrates with Immich's REST API using x-api-key authentication.
//
// Verified endpoints against https://api.immich.app/:
//   - POST /api/libraries/{id}/scan         (stable; requires library.update)
//   - GET  /api/libraries/{id}/statistics   (library asset statistics)
//   - GET  /api/queues                      (current queue status; falls back to legacy GET /api/jobs)
//   - GET  /api/jobs                        (legacy/deprecated queue status fallback for overlap detection)
//   - GET  /api/albums                      (list albums)
//   - POST /api/albums                      (create album matching R2 folder prefix)
//   - PUT  /api/albums/{id}/assets          (add indexed external-library asset IDs to album)
//   - POST /api/search/metadata             (locate indexed assets by originalFileName / originalPath)
//   - GET  /api/assets/{id}                 (inspect per-asset metadata/offline/thumbhash status)
//   - HEAD/GET /api/assets/{id}/thumbnail   (verify generated thumbnail & preview media availability)
type ImmichClient struct {
	baseURL    string
	apiKey     string
	libraryID  string
	r2Prefix   string
	httpClient *http.Client
}

// SetR2Prefix configures the bucket prefix stripped when matching object keys against
// Immich external-library asset paths (e.g. when rclone mounts bucket/<R2_PREFIX>).
func (c *ImmichClient) SetR2Prefix(prefix string) {
	p := strings.Trim(strings.TrimSpace(prefix), "/")
	if p != "" {
		p += "/"
	}
	c.r2Prefix = p
}

// FailedAlbumAsset records an individual asset ID that Immich rejected when adding to an album.
type FailedAlbumAsset struct {
	ID     string
	Reason string
}

// AddAlbumAssetsResult summarizes per-asset outcomes from AddAssetsToAlbumDetailed.
type AddAlbumAssetsResult struct {
	Succeeded     []string
	Failed        []FailedAlbumAsset
	AlbumNotFound bool
}

const (
	maxAlbumAssetsChunk   = 100
	metadataSearchPerPage = 250
	metadataSearchMaxPage = 10
)

// ImmichConfig configures the Immich REST API client.
type ImmichConfig struct {
	BaseURL   string
	APIKey    string
	LibraryID string
	Timeout   time.Duration
}

// LibraryStatistics holds summary counts returned by GET /api/libraries/{id}/statistics.
type LibraryStatistics struct {
	Photos int64 `json:"photos"`
	Videos int64 `json:"videos"`
	Total  int64 `json:"total"`
	Usage  int64 `json:"usage"`
}

// NewImmichClient creates a new Immich API client.
func NewImmichClient(cfg ImmichConfig) *ImmichClient {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &ImmichClient{
		baseURL:   strings.TrimRight(cfg.BaseURL, "/"),
		apiKey:    cfg.APIKey,
		libraryID: cfg.LibraryID,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// ScanLibrary triggers a scan for the configured external library via POST /api/libraries/{id}/scan.
func (c *ImmichClient) ScanLibrary(ctx context.Context) error {
	endpoint := fmt.Sprintf("%s/api/libraries/%s/scan", c.baseURL, c.libraryID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	c.setAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("immich scan request: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("immich scan returned status %d", resp.StatusCode)
	}
	return nil
}

// QueueCounts holds BullMQ-style job counts reported by Immich's queues API.
type QueueCounts struct {
	Active  int `json:"active"`
	Waiting int `json:"waiting"`
	Delayed int `json:"delayed"`
}

// Total returns active + waiting jobs currently in the queue.
func (q QueueCounts) Total() int {
	return q.Active + q.Waiting
}

// ImmichQueuesSnapshot reports live queue counts for library scans and thumbnail generation.
type ImmichQueuesSnapshot struct {
	Supported           bool        `json:"supported"`
	Library             QueueCounts `json:"library"`
	ThumbnailGeneration QueueCounts `json:"thumbnailGeneration"`
	CheckedAt           time.Time   `json:"checkedAt"`
}

// GetQueueStatuses fetches live library and thumbnailGeneration queue counts from
// GET /api/queues (falling back to legacy GET /api/jobs when needed).
func (c *ImmichClient) GetQueueStatuses(ctx context.Context) (*ImmichQueuesSnapshot, error) {
	snap, err := c.fetchQueuesModern(ctx)
	if err != nil {
		return nil, err
	}
	if snap.Supported {
		return snap, nil
	}
	return c.fetchQueuesLegacy(ctx)
}

func (c *ImmichClient) fetchQueuesModern(ctx context.Context) (*ImmichQueuesSnapshot, error) {
	snap := &ImmichQueuesSnapshot{CheckedAt: time.Now().UTC()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/queues", nil)
	if err != nil {
		return nil, err
	}
	c.setAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("immich queues request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusMethodNotAllowed {
		return snap, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("immich queues returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, err
	}

	var queues []struct {
		Name       string      `json:"name"`
		Statistics QueueCounts `json:"statistics"`
	}
	if err := json.Unmarshal(body, &queues); err != nil {
		return snap, nil
	}
	found := false
	for _, q := range queues {
		switch q.Name {
		case "library":
			snap.Library = q.Statistics
			found = true
		case "thumbnailGeneration":
			snap.ThumbnailGeneration = q.Statistics
			found = true
		}
	}
	snap.Supported = found
	return snap, nil
}

func (c *ImmichClient) fetchQueuesLegacy(ctx context.Context) (*ImmichQueuesSnapshot, error) {
	snap := &ImmichQueuesSnapshot{CheckedAt: time.Now().UTC()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/jobs", nil)
	if err != nil {
		return nil, err
	}
	c.setAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("immich jobs request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusMethodNotAllowed {
		return snap, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("immich jobs returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, err
	}

	var queues map[string]struct {
		JobCounts QueueCounts `json:"jobCounts"`
	}
	if err := json.Unmarshal(body, &queues); err != nil {
		return snap, nil
	}
	found := false
	if lib, ok := queues["library"]; ok {
		snap.Library = lib.JobCounts
		found = true
	}
	if thumb, ok := queues["thumbnailGeneration"]; ok {
		snap.ThumbnailGeneration = thumb.JobCounts
		found = true
	}
	snap.Supported = found
	return snap, nil
}

// IsLibraryScanRunning performs a best-effort check via GET /api/queues (current Immich API)
// with fallback to legacy GET /api/jobs to determine whether the Immich library queue
// currently has active or waiting jobs.
// Returns (false, false, nil) if neither endpoint is available/supported on the deployed Immich version.
func (c *ImmichClient) IsLibraryScanRunning(ctx context.Context) (running bool, supported bool, err error) {
	running, supported, err = c.checkLibraryQueueModern(ctx)
	if supported || err != nil {
		return running, supported, err
	}
	return c.checkLibraryQueueLegacy(ctx)
}

func (c *ImmichClient) checkLibraryQueueModern(ctx context.Context) (running bool, supported bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/queues", nil)
	if err != nil {
		return false, false, err
	}
	c.setAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, false, fmt.Errorf("immich queues request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusMethodNotAllowed {
		return false, false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, false, fmt.Errorf("immich queues returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return false, true, err
	}

	var queues []struct {
		Name       string `json:"name"`
		Statistics struct {
			Active  int `json:"active"`
			Waiting int `json:"waiting"`
			Delayed int `json:"delayed"`
		} `json:"statistics"`
	}
	if err := json.Unmarshal(body, &queues); err != nil {
		return false, false, nil
	}
	for _, q := range queues {
		if q.Name == "library" {
			return (q.Statistics.Active + q.Statistics.Waiting) > 0, true, nil
		}
	}
	return false, false, nil
}

func (c *ImmichClient) checkLibraryQueueLegacy(ctx context.Context) (running bool, supported bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/jobs", nil)
	if err != nil {
		return false, false, err
	}
	c.setAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, false, fmt.Errorf("immich jobs request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusMethodNotAllowed {
		return false, false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, false, fmt.Errorf("immich jobs returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return false, true, err
	}

	var queues map[string]struct {
		JobCounts struct {
			Active  int `json:"active"`
			Waiting int `json:"waiting"`
			Delayed int `json:"delayed"`
		} `json:"jobCounts"`
	}
	if err := json.Unmarshal(body, &queues); err != nil {
		// Response shape changed in a newer Immich version; treat overlap check as unsupported.
		return false, false, nil
	}
	libQueue, ok := queues["library"]
	if !ok {
		return false, false, nil
	}
	return (libQueue.JobCounts.Active + libQueue.JobCounts.Waiting) > 0, true, nil
}

// GetLibraryStatistics fetches library counts from GET /api/libraries/{id}/statistics.
func (c *ImmichClient) GetLibraryStatistics(ctx context.Context) (*LibraryStatistics, error) {
	endpoint := fmt.Sprintf("%s/api/libraries/%s/statistics", c.baseURL, c.libraryID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	c.setAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("immich library statistics request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("immich library statistics returned status %d", resp.StatusCode)
	}
	var stats LibraryStatistics
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&stats); err != nil {
		return nil, fmt.Errorf("decode immich library statistics: %w", err)
	}
	return &stats, nil
}

// ImmichAlbum represents the subset of Immich's album DTO used for folder-to-album syncing.
type ImmichAlbum struct {
	ID        string `json:"id"`
	AlbumName string `json:"albumName"`
}

// ListAlbums fetches all albums accessible to the API key via GET /api/albums.
func (c *ImmichClient) ListAlbums(ctx context.Context) ([]ImmichAlbum, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/albums", nil)
	if err != nil {
		return nil, err
	}
	c.setAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("immich list albums request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("immich list albums returned status %d", resp.StatusCode)
	}
	var albums []ImmichAlbum
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&albums); err != nil {
		return nil, fmt.Errorf("decode immich albums: %w", err)
	}
	return albums, nil
}

// CreateAlbum creates an album in Immich via POST /api/albums.
func (c *ImmichClient) CreateAlbum(ctx context.Context, name string) (*ImmichAlbum, error) {
	payload, err := json.Marshal(struct {
		AlbumName string `json:"albumName"`
	}{AlbumName: name})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/albums", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	c.setAuthHeaders(req)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("immich create album request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("immich create album returned status %d", resp.StatusCode)
	}
	var album ImmichAlbum
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&album); err != nil {
		return nil, fmt.Errorf("decode immich created album: %w", err)
	}
	return &album, nil
}

// AddAssetsToAlbum adds asset UUIDs to an existing Immich album via PUT /api/albums/{id}/assets.
// Duplicates are deduplicated both client-side and when Immich reports error="duplicate".
func (c *ImmichClient) AddAssetsToAlbum(ctx context.Context, albumID string, assetIDs []string) error {
	res, err := c.AddAssetsToAlbumDetailed(ctx, albumID, assetIDs)
	if err != nil {
		return err
	}
	if len(res.Failed) > 0 {
		first := res.Failed[0]
		return fmt.Errorf("immich add album assets reported %d failure(s) (first: %s:%s)", len(res.Failed), first.ID, first.Reason)
	}
	return nil
}

// AddAssetsToAlbumDetailed adds asset UUIDs to an existing Immich album in bounded chunks,
// reporting exact per-asset successes (including duplicates) and failures so callers never
// discard successfully added assets or re-add the whole batch when one asset fails.
func (c *ImmichClient) AddAssetsToAlbumDetailed(ctx context.Context, albumID string, assetIDs []string) (AddAlbumAssetsResult, error) {
	var out AddAlbumAssetsResult
	if len(assetIDs) == 0 {
		return out, nil
	}
	seen := make(map[string]struct{}, len(assetIDs))
	uniqueIDs := make([]string, 0, len(assetIDs))
	for _, id := range assetIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}
	if len(uniqueIDs) == 0 {
		return out, nil
	}

	endpoint := fmt.Sprintf("%s/api/albums/%s/assets", c.baseURL, albumID)
	for start := 0; start < len(uniqueIDs); start += maxAlbumAssetsChunk {
		end := start + maxAlbumAssetsChunk
		if end > len(uniqueIDs) {
			end = len(uniqueIDs)
		}
		chunk := uniqueIDs[start:end]

		payload, err := json.Marshal(struct {
			IDs []string `json:"ids"`
		}{IDs: chunk})
		if err != nil {
			return out, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(payload))
		if err != nil {
			return out, err
		}
		c.setAuthHeaders(req)
		req.Header.Set("Content-Type", "application/json")

		resp, err := c.httpClient.Do(req)
		if err != nil {
			// Preserve succeeded IDs from earlier chunks and mark remaining chunks failed.
			for _, id := range uniqueIDs[start:] {
				out.Failed = append(out.Failed, FailedAlbumAsset{ID: id, Reason: err.Error()})
			}
			return out, fmt.Errorf("immich add album assets request: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		resp.Body.Close()

		if resp.StatusCode == http.StatusNotFound {
			out.AlbumNotFound = true
			return out, fmt.Errorf("immich add album assets returned status %d", resp.StatusCode)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			for _, id := range uniqueIDs[start:] {
				out.Failed = append(out.Failed, FailedAlbumAsset{ID: id, Reason: fmt.Sprintf("http_%d", resp.StatusCode)})
			}
			return out, fmt.Errorf("immich add album assets returned status %d", resp.StatusCode)
		}

		trimmed := bytes.TrimSpace(body)
		if len(trimmed) > 0 && trimmed[0] == '[' {
			var results []struct {
				ID      string `json:"id"`
				Success bool   `json:"success"`
				Error   string `json:"error"`
			}
			if err := json.Unmarshal(trimmed, &results); err == nil {
				if len(results) == 0 {
					out.Succeeded = append(out.Succeeded, chunk...)
					continue
				}
				reported := make(map[string]struct{}, len(results))
				for _, r := range results {
					id := strings.TrimSpace(r.ID)
					if id == "" {
						continue
					}
					reported[id] = struct{}{}
					if r.Success || strings.EqualFold(r.Error, "duplicate") {
						out.Succeeded = append(out.Succeeded, id)
					} else {
						out.Failed = append(out.Failed, FailedAlbumAsset{ID: id, Reason: r.Error})
					}
				}
				// Any ID requested in this chunk omitted from a non-empty response array is retried.
				for _, id := range chunk {
					if _, ok := reported[id]; !ok {
						out.Failed = append(out.Failed, FailedAlbumAsset{ID: id, Reason: "missing_from_response"})
					}
				}
				continue
			}
		}
		// Non-array 2xx response means Immich accepted the entire chunk.
		out.Succeeded = append(out.Succeeded, chunk...)
	}
	return out, nil
}

// AssetDetail captures the subset of Immich's AssetResponseDto used for
// per-asset discovery and processing completion checks.
//
// API Limitation: Immich does not expose a dedicated per-asset job queue completion
// endpoint. Readiness is inferred conservatively from hasMetadata, thumbhash, !isOffline,
// !isTrashed, and HTTP 200 responses for both thumbnail and preview media endpoints.
type AssetDetail struct {
	ID               string `json:"id"`
	OriginalFileName string `json:"originalFileName"`
	OriginalPath     string `json:"originalPath"`
	Type             string `json:"type"`
	IsOffline        bool   `json:"isOffline"`
	IsTrashed        bool   `json:"isTrashed"`
	HasMetadata      bool   `json:"hasMetadata"`
	Thumbhash        string `json:"thumbhash"`
}

// GetAsset fetches detailed metadata for a single Immich asset via GET /api/assets/{id}.
func (c *ImmichClient) GetAsset(ctx context.Context, assetID string) (*AssetDetail, error) {
	if strings.TrimSpace(assetID) == "" {
		return nil, fmt.Errorf("immich asset ID is required")
	}
	endpoint := fmt.Sprintf("%s/api/assets/%s", c.baseURL, assetID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	c.setAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("immich get asset request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("immich get asset returned status %d", resp.StatusCode)
	}
	var detail AssetDetail
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&detail); err != nil {
		return nil, fmt.Errorf("decode immich asset detail: %w", err)
	}
	return &detail, nil
}

// CheckThumbnailAvailable verifies whether Immich has generated media for the given
// asset and size ("thumbnail" or "preview") via GET/HEAD /api/assets/{id}/thumbnail?size=<size>.
// Returns (available, supported, err). If the endpoint returns 401/403/501 it reports supported=false
// so callers can conservatively retain staged files rather than deleting prematurely.
func (c *ImmichClient) CheckThumbnailAvailable(ctx context.Context, assetID, size string) (available bool, supported bool, err error) {
	if strings.TrimSpace(assetID) == "" {
		return false, true, fmt.Errorf("immich asset ID is required")
	}
	if size == "" {
		size = "thumbnail"
	}
	endpoint := fmt.Sprintf("%s/api/assets/%s/thumbnail?size=%s", c.baseURL, assetID, size)

	// Try HEAD first to avoid transferring image bytes across loopback.
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, endpoint, nil)
	if err != nil {
		return false, false, err
	}
	c.setAuthHeaders(req)
	req.Header.Set("Accept", "*/*")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, true, fmt.Errorf("immich thumbnail check request: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	resp.Body.Close()

	if resp.StatusCode == http.StatusMethodNotAllowed {
		// Fall back to a bounded GET that reads at most 1 byte.
		getReq, gErr := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if gErr != nil {
			return false, false, gErr
		}
		c.setAuthHeaders(getReq)
		getReq.Header.Set("Accept", "*/*")
		getResp, gErr := c.httpClient.Do(getReq)
		if gErr != nil {
			return false, true, fmt.Errorf("immich thumbnail GET check: %w", gErr)
		}
		defer getResp.Body.Close()
		var probe [1]byte
		n, _ := io.ReadFull(getResp.Body, probe[:])
		switch getResp.StatusCode {
		case http.StatusOK:
			return n > 0, true, nil
		case http.StatusNotFound:
			return false, true, nil
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotImplemented:
			return false, false, nil
		default:
			if getResp.StatusCode >= 200 && getResp.StatusCode < 300 {
				return n > 0, true, nil
			}
			return false, true, fmt.Errorf("immich thumbnail GET returned status %d", getResp.StatusCode)
		}
	}

	switch resp.StatusCode {
	case http.StatusOK:
		return true, true, nil
	case http.StatusNotFound:
		return false, true, nil
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotImplemented:
		return false, false, nil
	default:
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return true, true, nil
		}
		return false, true, fmt.Errorf("immich thumbnail HEAD returned status %d", resp.StatusCode)
	}
}

// FindAssetByObjectKey looks up an indexed Immich asset matching objectKey (and optionally
// verifying it sits under externalLibPath). Handles R2_PREFIX stripping, pagination, and
// prefers non-trashed matches. Returns (nil, nil) if not yet discovered.
func (c *ImmichClient) FindAssetByObjectKey(ctx context.Context, objectKey, externalLibPath string) (*AssetDetail, error) {
	baseName := path.Base(objectKey)
	normalizedKey := strings.TrimLeft(strings.ReplaceAll(objectKey, "\\", "/"), "/")
	relKey := normalizedKey
	if c.r2Prefix != "" && strings.HasPrefix(normalizedKey, c.r2Prefix) {
		relKey = strings.TrimPrefix(normalizedKey, c.r2Prefix)
	}
	lib := strings.TrimRight(strings.ReplaceAll(externalLibPath, "\\", "/"), "/")
	var expectedFull, expectedRel string
	if lib != "" {
		expectedFull = lib + "/" + normalizedKey
		expectedRel = lib + "/" + relKey
	}

	var trashedMatch *AssetDetail
	for page := 1; page <= metadataSearchMaxPage; page++ {
		payload, err := json.Marshal(struct {
			OriginalFileName string `json:"originalFileName"`
			Size             int    `json:"size"`
			Page             int    `json:"page"`
		}{
			OriginalFileName: baseName,
			Size:             metadataSearchPerPage,
			Page:             page,
		})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/search/metadata", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		c.setAuthHeaders(req)
		req.Header.Set("Content-Type", "application/json")

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("immich search metadata request: %w", err)
		}
		var searchResp struct {
			Assets struct {
				Items    []AssetDetail   `json:"items"`
				NextPage json.RawMessage `json:"nextPage"`
			} `json:"assets"`
		}
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&searchResp)
		resp.Body.Close()

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("immich search metadata returned status %d", resp.StatusCode)
		}
		if decodeErr != nil {
			return nil, fmt.Errorf("decode immich search metadata: %w", decodeErr)
		}

		items := searchResp.Assets.Items
		if len(items) == 0 {
			break
		}
		for i := range items {
			normPath := strings.ReplaceAll(items[i].OriginalPath, "\\", "/")
			matched := (expectedFull != "" && normPath == expectedFull) ||
				(expectedRel != "" && normPath == expectedRel) ||
				normPath == normalizedKey || strings.HasSuffix(normPath, "/"+normalizedKey) ||
				(relKey != normalizedKey && (normPath == relKey || strings.HasSuffix(normPath, "/"+relKey)))
			if !matched {
				continue
			}
			it := items[i]
			if !it.IsTrashed {
				return &it, nil
			}
			if trashedMatch == nil {
				trashedMatch = &it
			}
		}

		if !hasNextPage(searchResp.Assets.NextPage) {
			break
		}
	}
	return trashedMatch, nil
}

func hasNextPage(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == `""` || trimmed == "0" || trimmed == "false" {
		return false
	}
	return true
}

// FindAssetIDByObjectKey looks up an already-indexed Immich asset corresponding to an R2 object key
// via POST /api/search/metadata. Returns ("", nil) if the asset is not yet indexed by Immich.
func (c *ImmichClient) FindAssetIDByObjectKey(ctx context.Context, objectKey string) (string, error) {
	detail, err := c.FindAssetByObjectKey(ctx, objectKey, "")
	if err != nil {
		return "", err
	}
	if detail == nil {
		return "", nil
	}
	return detail.ID, nil
}

func (c *ImmichClient) setAuthHeaders(req *http.Request) {
	req.Header.Set("x-api-key", c.apiKey)
	req.Header.Set("Accept", "application/json")
}
