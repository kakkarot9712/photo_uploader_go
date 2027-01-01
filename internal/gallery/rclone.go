// Package gallery integrates with rclone RC and Immich's REST API, and provides
// a debounced background worker that persists pending sync state in SQLite.
package gallery

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultMountInfoPath  = "/proc/self/mountinfo"
	defaultFSCheckTimeout = 5 * time.Second
)

// RcloneClient interacts with a private, loopback-bound rclone Remote Control server.
type RcloneClient struct {
	baseURL        string
	username       string
	password       string
	mountPath      string
	mergerFSPath   string
	vfsName        string
	r2Prefix       string
	mountInfoPath  string
	fsCheckTimeout time.Duration
	logger         *slog.Logger
	httpClient     *http.Client

	mu          sync.RWMutex
	resolvedVFS string
}

// RcloneConfig configures the rclone RC client.
type RcloneConfig struct {
	BaseURL        string
	Username       string
	Password       string
	MountPath      string
	MergerFSPath   string
	VFSName        string
	R2Prefix       string
	MountInfoPath  string
	FSCheckTimeout time.Duration
	Timeout        time.Duration
	Logger         *slog.Logger
}

// VFSStats holds a subset of fields returned by POST /vfs/stats.
type VFSStats struct {
	FS            string `json:"fs"`
	MetadataCache struct {
		Dirs  int64 `json:"dirs"`
		Files int64 `json:"files"`
	} `json:"metadataCache"`
	Opt struct {
		ReadOnly     bool  `json:"ReadOnly"`
		DirCacheTime int64 `json:"DirCacheTime"`
	} `json:"opt"`
}

// MountInfoEntry represents a parsed line from /proc/self/mountinfo.
type MountInfoEntry struct {
	MountPoint string
	FSType     string
	Source     string
}

// NewRcloneClient constructs an rclone RC client.
func NewRcloneClient(cfg RcloneConfig) *RcloneClient {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	fsTimeout := cfg.FSCheckTimeout
	if fsTimeout <= 0 {
		fsTimeout = defaultFSCheckTimeout
	}
	mountInfoPath := strings.TrimSpace(cfg.MountInfoPath)
	if mountInfoPath == "" {
		mountInfoPath = defaultMountInfoPath
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &RcloneClient{
		baseURL:        strings.TrimRight(cfg.BaseURL, "/"),
		username:       cfg.Username,
		password:       cfg.Password,
		mountPath:      strings.TrimSpace(cfg.MountPath),
		mergerFSPath:   strings.TrimSpace(cfg.MergerFSPath),
		vfsName:        strings.TrimSpace(cfg.VFSName),
		r2Prefix:       cfg.R2Prefix,
		mountInfoPath:  mountInfoPath,
		fsCheckTimeout: fsTimeout,
		logger:         logger,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// CheckAvailable verifies rclone RC responsiveness, VFS existence and health via
// POST /vfs/list and POST /vfs/stats, and (when RCLONE_MOUNT_PATH is configured)
// confirms the actual OS mount via /proc/self/mountinfo and a bounded directory check.
// It does not rely on POST /mount/listmounts because CLI/systemd mounts are omitted there.
func (c *RcloneClient) CheckAvailable(ctx context.Context) error {
	if _, err := c.post(ctx, "/rc/noop", map[string]any{}); err != nil {
		return fmt.Errorf("rclone rc unavailable: %w", err)
	}

	// Best-effort diagnostic query only; CLI/systemd-created mounts commonly return an empty list.
	mountListCount := -1
	if body, err := c.post(ctx, "/mount/listmounts", map[string]any{}); err == nil {
		var resp struct {
			MountPoints []struct {
				MountPoint string `json:"MountPoint"`
				Fs         string `json:"Fs"`
			} `json:"mountPoints"`
		}
		if jsonErr := json.Unmarshal(body, &resp); jsonErr == nil {
			mountListCount = len(resp.MountPoints)
		}
	}

	vfsName, err := c.verifyAndSelectVFS(ctx)
	if err != nil {
		return err
	}

	stats, err := c.GetVFSStats(ctx, vfsName)
	if err != nil {
		return err
	}

	c.mu.Lock()
	c.resolvedVFS = vfsName
	c.mu.Unlock()

	attrs := []any{
		slog.String("vfs", vfsName),
		slog.Int("mount_list_count", mountListCount),
		slog.Bool("read_only", stats.Opt.ReadOnly),
		slog.Int64("cached_dirs", stats.MetadataCache.Dirs),
		slog.Int64("cached_files", stats.MetadataCache.Files),
		slog.Duration("dir_cache_ttl", time.Duration(stats.Opt.DirCacheTime)),
	}

	if c.mountPath != "" {
		entry, err := c.verifyOSMount(ctx, c.mountPath)
		if err != nil {
			return err
		}
		if err := c.verifyMountAccessible(ctx, c.mountPath); err != nil {
			return err
		}
		attrs = append(attrs,
			slog.String("mount_path", entry.MountPoint),
			slog.String("fs_type", entry.FSType),
			slog.String("mount_source", entry.Source),
		)
	}

	if c.mergerFSPath != "" {
		entry, err := c.verifyOSMount(ctx, c.mergerFSPath)
		if err != nil {
			return fmt.Errorf("mergerfs mount check failed: %w", err)
		}
		if !strings.Contains(strings.ToLower(entry.FSType), "mergerfs") {
			return fmt.Errorf("mergerfs mount path %q has unexpected fstype %q", entry.MountPoint, entry.FSType)
		}
		if err := c.verifyMountAccessible(ctx, c.mergerFSPath); err != nil {
			return fmt.Errorf("mergerfs mount inaccessible: %w", err)
		}
		attrs = append(attrs,
			slog.String("mergerfs_mount_path", entry.MountPoint),
			slog.String("mergerfs_fs_type", entry.FSType),
		)
	}

	c.logger.Debug("rclone health check passed", attrs...)
	return nil
}

// CheckMergerFSHealth validates that the configured mergerfs mount is mounted,
// has a mergerfs fstype, is readable, and is not unexpectedly empty when the
// underlying rclone mount contains entries.
func (c *RcloneClient) CheckMergerFSHealth(ctx context.Context) error {
	if c.mergerFSPath == "" {
		return nil
	}
	entry, err := c.verifyOSMount(ctx, c.mergerFSPath)
	if err != nil {
		return fmt.Errorf("mergerfs mount unhealthy: %w", err)
	}
	if !strings.Contains(strings.ToLower(entry.FSType), "mergerfs") {
		return fmt.Errorf("mergerfs mount path %q has unexpected fstype %q", entry.MountPoint, entry.FSType)
	}
	if err := c.verifyMountAccessible(ctx, c.mergerFSPath); err != nil {
		return fmt.Errorf("mergerfs mount inaccessible: %w", err)
	}
	if c.mountPath != "" {
		rcloneEmpty, rErr := isDirEmptyBounded(ctx, c.mountPath, c.fsCheckTimeout)
		unionEmpty, uErr := isDirEmptyBounded(ctx, c.mergerFSPath, c.fsCheckTimeout)
		if rErr == nil && uErr == nil && !rcloneEmpty && unionEmpty {
			return fmt.Errorf("mergerfs mount %q is unexpectedly empty while rclone mount %q is non-empty", c.mergerFSPath, c.mountPath)
		}
	}
	return nil
}

// ConfirmObjectReadable opens and reads 1 byte of objectKey under mountRoot (either
// RCLONE_MOUNT_PATH or MERGERFS_MOUNT_PATH) to prove actual read access—not just
// directory listing or cached stat metadata—and returns its FileInfo.
func (c *RcloneClient) ConfirmObjectReadable(ctx context.Context, mountRoot, objectKey string, expectedSize int64) (os.FileInfo, error) {
	if strings.TrimSpace(mountRoot) == "" {
		return nil, errors.New("mount root is not configured")
	}
	rel := strings.TrimPrefix(objectKey, c.r2Prefix)
	cleanRoot := filepath.Clean(mountRoot)
	cleanFull := filepath.Clean(filepath.Join(cleanRoot, filepath.FromSlash(rel)))
	if !strings.HasPrefix(cleanFull, cleanRoot+string(os.PathSeparator)) {
		return nil, errors.New("resolved mount path escapes mount root")
	}
	var fi os.FileInfo
	err := runWithTimeout(ctx, c.fsCheckTimeout, func() error {
		info, statErr := os.Stat(cleanFull)
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("mount path %q is not a regular file", rel)
		}
		if expectedSize > 0 && info.Size() != expectedSize {
			return fmt.Errorf("mount file size %d does not match expected %d", info.Size(), expectedSize)
		}
		f, openErr := os.Open(cleanFull)
		if openErr != nil {
			return openErr
		}
		defer f.Close()
		var b [1]byte
		if info.Size() > 0 {
			n, rErr := f.Read(b[:])
			if n == 0 && rErr != nil {
				return fmt.Errorf("read probe failed for %q: %w", rel, rErr)
			}
		}
		fi = info
		return nil
	})
	if err != nil {
		return nil, err
	}
	return fi, nil
}

func isDirEmptyBounded(ctx context.Context, dirPath string, timeout time.Duration) (bool, error) {
	empty := false
	err := runWithTimeout(ctx, timeout, func() error {
		d, err := os.Open(dirPath)
		if err != nil {
			return err
		}
		defer d.Close()
		entries, err := d.ReadDir(1)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		empty = len(entries) == 0
		return nil
	})
	return empty, err
}

// MountPath returns the configured rclone mount path (may be empty).
func (c *RcloneClient) MountPath() string { return c.mountPath }

// MergerFSPath returns the configured mergerfs mount path (may be empty).
func (c *RcloneClient) MergerFSPath() string { return c.mergerFSPath }

// ListVFS returns the active VFS identifiers reported by POST /vfs/list.
func (c *RcloneClient) ListVFS(ctx context.Context) ([]string, error) {
	body, err := c.post(ctx, "/vfs/list", map[string]any{})
	if err != nil {
		return nil, fmt.Errorf("rclone vfs/list: %w", err)
	}
	var resp struct {
		VFSes []string `json:"vfses"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("decode rclone vfs/list response: %w", err)
	}
	return resp.VFSes, nil
}

// GetVFSStats queries POST /vfs/stats for the explicit VFS identifier.
func (c *RcloneClient) GetVFSStats(ctx context.Context, vfsName string) (*VFSStats, error) {
	if strings.TrimSpace(vfsName) == "" {
		return nil, errors.New("rclone vfs name is required for vfs/stats")
	}
	body, err := c.post(ctx, "/vfs/stats", map[string]any{"fs": vfsName})
	if err != nil {
		return nil, fmt.Errorf("rclone vfs/stats for %q: %w", vfsName, err)
	}
	var stats VFSStats
	if err := json.Unmarshal(body, &stats); err != nil {
		return nil, fmt.Errorf("decode rclone vfs/stats response for %q: %w", vfsName, err)
	}
	return &stats, nil
}

func (c *RcloneClient) verifyAndSelectVFS(ctx context.Context) (string, error) {
	vfses, err := c.ListVFS(ctx)
	if err != nil {
		return "", err
	}
	if len(vfses) == 0 {
		return "", errors.New("rclone reports no active VFS instances")
	}
	if c.vfsName != "" {
		for _, v := range vfses {
			if v == c.vfsName {
				return v, nil
			}
		}
		return "", fmt.Errorf("expected rclone VFS %q not found (available: %s)", c.vfsName, strings.Join(vfses, ", "))
	}
	if len(vfses) > 1 {
		return "", fmt.Errorf("multiple rclone VFS instances active (%s); set RCLONE_VFS_NAME explicitly", strings.Join(vfses, ", "))
	}
	return vfses[0], nil
}

func (c *RcloneClient) resolveVFSForOperation(ctx context.Context) (string, error) {
	if c.vfsName != "" {
		return c.vfsName, nil
	}
	c.mu.RLock()
	cached := c.resolvedVFS
	c.mu.RUnlock()
	if cached != "" {
		return cached, nil
	}
	selected, err := c.verifyAndSelectVFS(ctx)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.resolvedVFS = selected
	c.mu.Unlock()
	return selected, nil
}

// Forget invalidates the VFS directory cache for the given object keys (or the root cache if empty)
// using the explicit VFS identifier.
func (c *RcloneClient) Forget(ctx context.Context, objectKeys []string) error {
	vfsName, err := c.resolveVFSForOperation(ctx)
	if err != nil {
		return err
	}
	payload := map[string]any{"fs": vfsName}
	if len(objectKeys) > 0 {
		setDirParams(payload, uniqueDirs(objectKeys, c.r2Prefix))
	}
	if _, err := c.post(ctx, "/vfs/forget", payload); err != nil {
		return fmt.Errorf("rclone vfs/forget for %q: %w", vfsName, err)
	}
	return nil
}

// Refresh asks rclone to refresh the VFS directory cache for the affected directories
// using the explicit VFS identifier. When objectKeys is non-empty, only those exact
// directories are refreshed (non-recursively); newly created or removed directories
// missing from the VFS cache are resolved via their nearest cached ancestor.
// When objectKeys is empty (e.g. a manual full scan), the full VFS is refreshed recursively.
func (c *RcloneClient) Refresh(ctx context.Context, objectKeys []string) error {
	if len(objectKeys) == 0 {
		// Full recursive refresh can exceed the default 30s request timeout on large buckets.
		return c.WarmCache(ctx)
	}
	return c.refreshWithClient(ctx, c.httpClient, objectKeys)
}

// WarmCache performs a full recursive rclone VFS directory cache refresh using a
// longer HTTP client timeout suited for cold-start warming after a server reboot.
func (c *RcloneClient) WarmCache(ctx context.Context) error {
	warmClient := *c.httpClient
	if warmClient.Timeout < 3*time.Minute {
		warmClient.Timeout = 3 * time.Minute
	}
	return c.refreshWithClient(ctx, &warmClient, nil)
}

func (c *RcloneClient) refreshWithClient(ctx context.Context, httpClient *http.Client, objectKeys []string) error {
	vfsName, err := c.resolveVFSForOperation(ctx)
	if err != nil {
		return err
	}

	if len(objectKeys) == 0 {
		results, err := c.postRefreshWithClient(ctx, httpClient, vfsName, nil, true)
		if err != nil {
			return err
		}
		if status, ok := lookupRefreshResult(results, ""); ok && !strings.EqualFold(status, "OK") {
			return fmt.Errorf("rclone vfs/refresh for %q root: %s", vfsName, status)
		}
		c.logger.Debug("rclone full vfs/refresh completed", slog.String("vfs", vfsName))
		return nil
	}

	dirs := uniqueDirs(objectKeys, c.r2Prefix)
	results, err := c.postRefreshWithClient(ctx, httpClient, vfsName, dirs, false)
	if err != nil {
		return err
	}

	refreshedOK := make(map[string]bool, len(dirs))
	var missingDirs []string
	for _, d := range dirs {
		status, ok := lookupRefreshResult(results, d)
		if !ok || strings.EqualFold(status, "OK") {
			refreshedOK[d] = true
			continue
		}
		if d == "" {
			return fmt.Errorf("rclone vfs/refresh for %q root: %s", vfsName, status)
		}
		if !isNotFoundRefreshStatus(status) {
			return fmt.Errorf("rclone vfs/refresh for %q dir %q: %s", vfsName, d, status)
		}
		missingDirs = append(missingDirs, d)
	}

	for _, d := range missingDirs {
		if err := c.refreshMissingDirViaAncestor(ctx, vfsName, d, refreshedOK); err != nil {
			return err
		}
	}

	c.logger.Debug("rclone targeted vfs/refresh completed",
		slog.String("vfs", vfsName),
		slog.Int("dir_count", len(dirs)),
		slog.Int("ancestor_recoveries", len(missingDirs)),
	)
	return nil
}

func (c *RcloneClient) postRefresh(ctx context.Context, vfsName string, dirs []string, recursive bool) (map[string]string, error) {
	return c.postRefreshWithClient(ctx, c.httpClient, vfsName, dirs, recursive)
}

func (c *RcloneClient) postRefreshWithClient(ctx context.Context, httpClient *http.Client, vfsName string, dirs []string, recursive bool) (map[string]string, error) {
	payload := map[string]any{
		"fs": vfsName,
	}
	if recursive {
		payload["recursive"] = "true"
	}
	if len(dirs) > 0 {
		setDirParams(payload, dirs)
	}
	respBody, err := c.postWithClient(ctx, httpClient, "/vfs/refresh", payload)
	if err != nil {
		return nil, fmt.Errorf("rclone vfs/refresh for %q: %w", vfsName, err)
	}
	var resp struct {
		Result map[string]string `json:"result"`
	}
	if len(bytes.TrimSpace(respBody)) > 0 {
		if err := json.Unmarshal(respBody, &resp); err != nil {
			return nil, fmt.Errorf("decode rclone vfs/refresh response for %q: %w", vfsName, err)
		}
	}
	return resp.Result, nil
}

func (c *RcloneClient) refreshMissingDirViaAncestor(ctx context.Context, vfsName, targetDir string, refreshedOK map[string]bool) error {
	var ancestors []string
	cur := parentDir(targetDir)
	for {
		ancestors = append(ancestors, cur)
		if cur == "" {
			break
		}
		cur = parentDir(cur)
	}

	foundIdx := -1
	for i, anc := range ancestors {
		if refreshedOK[anc] {
			foundIdx = i
			break
		}
		results, err := c.postRefresh(ctx, vfsName, []string{anc}, false)
		if err != nil {
			return err
		}
		status, ok := lookupRefreshResult(results, anc)
		if !ok || strings.EqualFold(status, "OK") {
			refreshedOK[anc] = true
			foundIdx = i
			break
		}
		if anc == "" {
			return fmt.Errorf("rclone vfs/refresh for %q root while recovering %q: %s", vfsName, targetDir, status)
		}
		if !isNotFoundRefreshStatus(status) {
			return fmt.Errorf("rclone vfs/refresh for %q dir %q: %s", vfsName, anc, status)
		}
	}
	if foundIdx < 0 {
		return fmt.Errorf("rclone vfs/refresh for %q could not locate cached ancestor for %q", vfsName, targetDir)
	}

	for i := foundIdx - 1; i >= 0; i-- {
		child := ancestors[i]
		results, err := c.postRefresh(ctx, vfsName, []string{child}, false)
		if err != nil {
			return err
		}
		status, ok := lookupRefreshResult(results, child)
		if !ok || strings.EqualFold(status, "OK") {
			refreshedOK[child] = true
			continue
		}
		if isNotFoundRefreshStatus(status) {
			c.logger.Debug("rclone vfs/refresh path absent after ancestor refresh",
				slog.String("vfs", vfsName),
				slog.String("dir", child),
				slog.String("target_dir", targetDir),
			)
			return nil
		}
		return fmt.Errorf("rclone vfs/refresh for %q dir %q: %s", vfsName, child, status)
	}

	results, err := c.postRefresh(ctx, vfsName, []string{targetDir}, false)
	if err != nil {
		return err
	}
	status, ok := lookupRefreshResult(results, targetDir)
	if !ok || strings.EqualFold(status, "OK") {
		refreshedOK[targetDir] = true
		return nil
	}
	if isNotFoundRefreshStatus(status) {
		c.logger.Debug("rclone vfs/refresh target absent after ancestor refresh",
			slog.String("vfs", vfsName),
			slog.String("dir", targetDir),
		)
		return nil
	}
	return fmt.Errorf("rclone vfs/refresh for %q dir %q: %s", vfsName, targetDir, status)
}

// ConfirmPathState checks on disk (when RCLONE_MOUNT_PATH is configured) whether an object key
// is visible or absent, using a bounded timeout. If RCLONE_MOUNT_PATH is empty, it returns nil.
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

	err := runWithTimeout(ctx, c.fsCheckTimeout, func() error {
		_, statErr := os.Stat(cleanFull)
		return statErr
	})
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("stat mount object %q timed out or cancelled: %w", rel, err)
	}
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

func (c *RcloneClient) verifyOSMount(ctx context.Context, mountPath string) (*MountInfoEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cleanTarget := filepath.Clean(mountPath)
	f, err := os.Open(c.mountInfoPath)
	if err != nil {
		return nil, fmt.Errorf("open mountinfo %q: %w", c.mountInfoPath, err)
	}
	defer f.Close()

	entries, err := parseMountInfo(f)
	if err != nil {
		return nil, fmt.Errorf("parse mountinfo %q: %w", c.mountInfoPath, err)
	}
	var matched *MountInfoEntry
	for i := range entries {
		if filepath.Clean(entries[i].MountPoint) == cleanTarget {
			e := entries[i]
			matched = &e
		}
	}
	if matched == nil {
		return nil, fmt.Errorf("rclone mount path %q is not an active mount in %s", cleanTarget, c.mountInfoPath)
	}
	return matched, nil
}

func (c *RcloneClient) verifyMountAccessible(ctx context.Context, mountPath string) error {
	cleanTarget := filepath.Clean(mountPath)
	err := runWithTimeout(ctx, c.fsCheckTimeout, func() error {
		info, statErr := os.Stat(cleanTarget)
		if statErr != nil {
			return fmt.Errorf("stat rclone mount path %q: %w", cleanTarget, statErr)
		}
		if !info.IsDir() {
			return fmt.Errorf("rclone mount path %q is not a directory", cleanTarget)
		}
		dir, openErr := os.Open(cleanTarget)
		if openErr != nil {
			return fmt.Errorf("open rclone mount path %q: %w", cleanTarget, openErr)
		}
		defer dir.Close()
		if _, readErr := dir.ReadDir(1); readErr != nil && !errors.Is(readErr, io.EOF) {
			return fmt.Errorf("read rclone mount path %q: %w", cleanTarget, readErr)
		}
		return nil
	})
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("rclone mount path %q accessibility check timed out after %s", cleanTarget, c.fsCheckTimeout)
	}
	return err
}

func runWithTimeout(ctx context.Context, timeout time.Duration, fn func() error) error {
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- fn()
	}()

	select {
	case err := <-done:
		return err
	case <-checkCtx.Done():
		return checkCtx.Err()
	}
}

// parseMountInfo parses Linux /proc/self/mountinfo lines according to proc(5).
func parseMountInfo(r io.Reader) ([]MountInfoEntry, error) {
	var entries []MountInfoEntry
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		before, after, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		leftFields := strings.Fields(before)
		rightFields := strings.Fields(after)
		if len(leftFields) < 5 || len(rightFields) < 1 {
			continue
		}
		entry := MountInfoEntry{
			MountPoint: unescapeMountInfoPath(leftFields[4]),
			FSType:     rightFields[0],
		}
		if len(rightFields) >= 2 {
			entry.Source = unescapeMountInfoPath(rightFields[1])
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

// unescapeMountInfoPath decodes octal escapes (e.g. \040 for space) used in /proc/self/mountinfo.
func unescapeMountInfoPath(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if isOctalDigit(s[i+1]) && isOctalDigit(s[i+2]) && isOctalDigit(s[i+3]) {
				val := (s[i+1]-'0')*64 + (s[i+2]-'0')*8 + (s[i+3] - '0')
				b.WriteByte(val)
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctalDigit(c byte) bool {
	return c >= '0' && c <= '7'
}

func (c *RcloneClient) post(ctx context.Context, endpoint string, payload map[string]any) ([]byte, error) {
	return c.postWithClient(ctx, c.httpClient, endpoint, payload)
}

func (c *RcloneClient) postWithClient(ctx context.Context, httpClient *http.Client, endpoint string, payload map[string]any) ([]byte, error) {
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

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var rcErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(respBody, &rcErr) == nil && strings.TrimSpace(rcErr.Error) != "" {
			msg := strings.TrimSpace(rcErr.Error)
			if len(msg) > 256 {
				msg = msg[:256]
			}
			return nil, fmt.Errorf("rclone %s returned status %d: %s", endpoint, resp.StatusCode, msg)
		}
		return nil, fmt.Errorf("rclone %s returned status %d", endpoint, resp.StatusCode)
	}
	return respBody, nil
}

func setDirParams(payload map[string]any, dirs []string) {
	for i, d := range dirs {
		key := "dir"
		if i > 0 {
			key = fmt.Sprintf("dir%d", i+1)
		}
		payload[key] = d
	}
}

func lookupRefreshResult(results map[string]string, dir string) (string, bool) {
	if len(results) == 0 {
		return "", false
	}
	if status, ok := results[dir]; ok {
		return status, true
	}
	trimmed := strings.Trim(dir, "/")
	if trimmed != dir {
		if status, ok := results[trimmed]; ok {
			return status, true
		}
	}
	if trimmed != "" {
		if status, ok := results[trimmed+"/"]; ok {
			return status, true
		}
	}
	return "", false
}

func isNotFoundRefreshStatus(status string) bool {
	lower := strings.ToLower(strings.TrimSpace(status))
	return strings.Contains(lower, "does not exist") ||
		strings.Contains(lower, "not found") ||
		strings.Contains(lower, "no such file")
}

func parentDir(dir string) string {
	cleaned := strings.Trim(dir, "/")
	if cleaned == "" {
		return ""
	}
	p := path.Dir(cleaned)
	if p == "." || p == "/" {
		return ""
	}
	return strings.Trim(p, "/")
}

func uniqueDirs(objectKeys []string, prefix string) []string {
	cleanPrefix := strings.TrimLeft(prefix, "/")
	if cleanPrefix != "" && !strings.HasSuffix(cleanPrefix, "/") {
		cleanPrefix += "/"
	}
	seen := make(map[string]struct{}, len(objectKeys))
	var out []string
	for _, k := range objectKeys {
		rel := strings.TrimLeft(k, "/")
		if cleanPrefix != "" {
			rel = strings.TrimPrefix(rel, cleanPrefix)
		}
		dir := path.Dir(rel)
		if dir == "." || dir == "/" {
			dir = ""
		} else {
			dir = strings.Trim(dir, "/")
		}
		if _, exists := seen[dir]; exists {
			continue
		}
		seen[dir] = struct{}{}
		out = append(out, dir)
	}
	sort.Strings(out)
	return out
}
