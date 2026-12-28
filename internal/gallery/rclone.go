// Package gallery integrates with rclone RC and Immich's REST API, and provides
// a debounced background worker that persists pending sync state in SQLite.
package gallery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// RcloneClient interacts with a private, loopback-bound rclone Remote Control server.
type RcloneClient struct {
	baseURL    string
	username   string
	password   string
	mountPath  string
	r2Prefix   string
	httpClient *http.Client
}

// RcloneConfig configures the rclone RC client.
type RcloneConfig struct {
	BaseURL   string
	Username  string
	Password  string
	MountPath string
	R2Prefix  string
	Timeout   time.Duration
}

// NewRcloneClient constructs an rclone RC client.
func NewRcloneClient(cfg RcloneConfig) *RcloneClient {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &RcloneClient{
		baseURL:   strings.TrimRight(cfg.BaseURL, "/"),
		username:  cfg.Username,
		password:  cfg.Password,
		mountPath: strings.TrimSpace(cfg.MountPath),
		r2Prefix:  cfg.R2Prefix,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// CheckAvailable verifies the rclone RC API responds and, when reported, that a mount is active.
// If RCLONE_MOUNT_PATH is configured, it also verifies the mount directory is accessible on disk.
func (c *RcloneClient) CheckAvailable(ctx context.Context) error {
	if _, err := c.post(ctx, "/rc/noop", map[string]any{}); err != nil {
		return fmt.Errorf("rclone rc unavailable: %w", err)
	}

	body, err := c.post(ctx, "/mount/listmounts", map[string]any{})
	if err == nil {
		var resp struct {
			MountPoints []struct {
				MountPoint string `json:"MountPoint"`
				Fs         string `json:"Fs"`
			} `json:"mountPoints"`
		}
		if jsonErr := json.Unmarshal(body, &resp); jsonErr == nil {
			if len(resp.MountPoints) == 0 && c.mountPath == "" {
				return errors.New("rclone reports no active mount points")
			}
		}
	}
	// If /mount/listmounts fails (e.g. older version or standalone VFS RC), fall through to filesystem check.

	if c.mountPath != "" {
		info, statErr := os.Stat(c.mountPath)
		if statErr != nil {
			return fmt.Errorf("rclone mount path %q unavailable: %w", c.mountPath, statErr)
		}
		if !info.IsDir() {
			return fmt.Errorf("rclone mount path %q is not a directory", c.mountPath)
		}
	}
	return nil
}

// Forget invalidates the VFS directory cache for the given object keys (or the root cache if empty).
func (c *RcloneClient) Forget(ctx context.Context, objectKeys []string) error {
	payload := make(map[string]any)
	if len(objectKeys) > 0 {
		dirs := uniqueDirs(objectKeys, c.r2Prefix)
		for i, d := range dirs {
			key := "dir"
			if i > 0 {
				key = fmt.Sprintf("dir%d", i)
			}
			payload[key] = d
		}
	}
	if _, err := c.post(ctx, "/vfs/forget", payload); err != nil {
		return fmt.Errorf("rclone vfs/forget: %w", err)
	}
	return nil
}

// Refresh asks rclone to refresh the VFS directory cache for the affected directories.
func (c *RcloneClient) Refresh(ctx context.Context, objectKeys []string) error {
	payload := map[string]any{"recursive": true}
	if len(objectKeys) > 0 {
		dirs := uniqueDirs(objectKeys, c.r2Prefix)
		payload = make(map[string]any)
		for i, d := range dirs {
			key := "dir"
			if i > 0 {
				key = fmt.Sprintf("dir%d", i)
			}
			payload[key] = d
		}
		payload["recursive"] = true
	}
	if _, err := c.post(ctx, "/vfs/refresh", payload); err != nil {
		return fmt.Errorf("rclone vfs/refresh: %w", err)
	}
	return nil
}

// ConfirmPathState checks on disk (when RCLONE_MOUNT_PATH is configured) whether an object key
// is visible or absent. If RCLONE_MOUNT_PATH is empty, it returns nil immediately.
func (c *RcloneClient) ConfirmPathState(ctx context.Context, objectKey string, expectExists bool) error {
	if c.mountPath == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	rel := strings.TrimPrefix(objectKey, c.r2Prefix)
	full := filepath.Join(c.mountPath, filepath.FromSlash(rel))
	cleanRoot := filepath.Clean(c.mountPath)
	cleanFull := filepath.Clean(full)
	if !strings.HasPrefix(cleanFull, cleanRoot+string(os.PathSeparator)) && cleanFull != cleanRoot {
		return fmt.Errorf("resolved mount path escapes mount root")
	}

	_, err := os.Stat(cleanFull)
	if expectExists && err != nil {
		return fmt.Errorf("expected object %q to be visible in mount: %w", rel, err)
	}
	if !expectExists && err == nil {
		return fmt.Errorf("expected object %q to be absent from mount", rel)
	}
	if !expectExists && err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat mount object %q: %w", rel, err)
	}
	return nil
}

func (c *RcloneClient) post(ctx context.Context, endpoint string, payload map[string]any) ([]byte, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("rclone %s returned status %d", endpoint, resp.StatusCode)
	}
	return respBody, nil
}

func uniqueDirs(objectKeys []string, prefix string) []string {
	seen := make(map[string]struct{}, len(objectKeys))
	var out []string
	for _, k := range objectKeys {
		rel := strings.TrimPrefix(k, prefix)
		dir := path.Dir(rel)
		if dir == "." || dir == "/" {
			dir = ""
		}
		if _, exists := seen[dir]; exists {
			continue
		}
		seen[dir] = struct{}{}
		out = append(out, dir)
	}
	return out
}
