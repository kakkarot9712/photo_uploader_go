package gallery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ImmichClient integrates with Immich's REST API using x-api-key authentication.
//
// Verified endpoints against https://api.immich.app/:
//   - POST /api/libraries/{id}/scan         (stable; requires library.update)
//   - GET  /api/libraries/{id}/statistics   (library asset statistics)
//   - GET  /api/jobs                        (legacy/deprecated queue status; used best-effort for overlap detection)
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

// IsLibraryScanRunning performs a best-effort check via GET /api/jobs to determine whether
// the Immich library queue currently has active or waiting jobs.
// Returns (false, false, nil) if the endpoint is unavailable/unsupported on the deployed Immich version.
func (c *ImmichClient) IsLibraryScanRunning(ctx context.Context) (running bool, supported bool, err error) {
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

func (c *ImmichClient) setAuthHeaders(req *http.Request) {
	req.Header.Set("x-api-key", c.apiKey)
	req.Header.Set("Accept", "application/json")
}
