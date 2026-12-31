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
	httpClient *http.Client
}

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
	if len(assetIDs) == 0 {
		return nil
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
		return nil
	}
	payload, err := json.Marshal(struct {
		IDs []string `json:"ids"`
	}{IDs: uniqueIDs})
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/api/albums/%s/assets", c.baseURL, albumID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	c.setAuthHeaders(req)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("immich add album assets request: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("immich add album assets returned status %d", resp.StatusCode)
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var results []struct {
			ID      string `json:"id"`
			Success bool   `json:"success"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal(trimmed, &results); err == nil {
			var failedCount int
			var firstErr string
			for _, r := range results {
				if r.Success || strings.EqualFold(r.Error, "duplicate") {
					continue
				}
				failedCount++
				if firstErr == "" {
					firstErr = fmt.Sprintf("%s:%s", r.ID, r.Error)
				}
			}
			if failedCount > 0 {
				return fmt.Errorf("immich add album assets reported %d failure(s) (first: %s)", failedCount, firstErr)
			}
		}
	}
	return nil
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
// verifying it sits under externalLibPath). Returns (nil, nil) if not yet discovered.
func (c *ImmichClient) FindAssetByObjectKey(ctx context.Context, objectKey, externalLibPath string) (*AssetDetail, error) {
	baseName := path.Base(objectKey)
	payload, err := json.Marshal(struct {
		OriginalFileName string `json:"originalFileName"`
	}{OriginalFileName: baseName})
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
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("immich search metadata returned status %d", resp.StatusCode)
	}
	var searchResp struct {
		Assets struct {
			Items []AssetDetail `json:"items"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&searchResp); err != nil {
		return nil, fmt.Errorf("decode immich search metadata: %w", err)
	}

	items := searchResp.Assets.Items
	if len(items) == 0 {
		return nil, nil
	}
	normalizedKey := strings.TrimLeft(objectKey, "/")
	expectedFull := ""
	if lib := strings.TrimRight(strings.ReplaceAll(externalLibPath, "\\", "/"), "/"); lib != "" {
		expectedFull = lib + "/" + normalizedKey
	}
	for i := range items {
		normPath := strings.ReplaceAll(items[i].OriginalPath, "\\", "/")
		if expectedFull != "" && normPath == expectedFull {
			it := items[i]
			return &it, nil
		}
		if normPath == normalizedKey || strings.HasSuffix(normPath, "/"+normalizedKey) {
			it := items[i]
			return &it, nil
		}
	}
	return nil, nil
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
