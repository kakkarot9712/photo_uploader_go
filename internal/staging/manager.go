// Package staging manages safe, streaming local-first photo staging on the
// Raspberry Pi before mergerfs exposes originals to Immich and before background
// upload to Cloudflare R2 completes.
package staging

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"photo-vault/internal/storage"
)

const (
	streamBufSize      = 64 * 1024 // 64 KiB streaming buffer (low RAM on Raspberry Pi)
	magicByteHeaderLen = 64
)

var (
	// ErrCapacityExceeded indicates staging quota or minimum free disk space would be violated.
	ErrCapacityExceeded = errors.New("local staging capacity exhausted")
	// ErrConcurrencyLimit indicates too many simultaneous local staging writes are in progress.
	ErrConcurrencyLimit = errors.New("local staging concurrency limit reached")
	// ErrAlreadyExists indicates a staged file already exists at the target key (never overwrite).
	ErrAlreadyExists = errors.New("staged file already exists")
	// ErrSymlinkDetected indicates a path component is a symlink (rejected for safety).
	ErrSymlinkDetected = errors.New("symlink detected in staging path")
	// ErrCrossFilesystem indicates temp and staging directories reside on different filesystems.
	ErrCrossFilesystem = errors.New("staging temp directory and staging directory must reside on the same filesystem")
	// ErrSizeMismatch indicates the streamed byte count did not match the declared file size.
	ErrSizeMismatch = errors.New("uploaded size does not match declared size")
	// ErrInvalidMedia indicates the streamed file header did not match an allowed media signature.
	ErrInvalidMedia = errors.New("invalid media signature")
)

// Config configures the local staging Manager.
type Config struct {
	StagingPath      string
	TempPath         string
	MaxSizeBytes     int64
	MinFreeBytes     int64
	MaxFileSizeBytes int64
	MaxConcurrent    int
	Logger           *slog.Logger
}

// StagedFile describes a successfully validated and atomically published staged file.
type StagedFile struct {
	ObjectKey    string
	StagingPath  string
	Size         int64
	SHA256Hex    string
	MD5Hex       string
	ModTime      time.Time
	DetectedMIME string
	Duration     time.Duration
}

// Stats summarizes local staging disk usage and health.
type Stats struct {
	UsedBytes       int64  `json:"usedBytes"`
	MaxBytes        int64  `json:"maxBytes"`
	FreeBytes       int64  `json:"freeBytes"`
	MinFreeBytes    int64  `json:"minFreeBytes"`
	FileCount       int64  `json:"fileCount"`
	TempFileCount   int64  `json:"tempFileCount"`
	Healthy         bool   `json:"healthy"`
	UnhealthyReason string `json:"unhealthyReason,omitempty"`
}

// Manager owns safe streaming writes, atomic publication, quota enforcement,
// orphan cleanup, and safe deletion inside the local staging directory.
type Manager struct {
	stagingPath      string
	tempPath         string
	maxSizeBytes     int64
	minFreeBytes     int64
	maxFileSizeBytes int64
	maxConcurrent    int
	logger           *slog.Logger

	mu            sync.Mutex
	reservedBytes int64
	activeTemps   map[string]struct{}
	sem           chan struct{}
	now           func() time.Time
}

// NewManager creates a local staging Manager.
func NewManager(cfg Config) (*Manager, error) {
	if strings.TrimSpace(cfg.StagingPath) == "" || strings.TrimSpace(cfg.TempPath) == "" {
		return nil, errors.New("staging path and temp path are required")
	}
	cleanStage := filepath.Clean(cfg.StagingPath)
	cleanTemp := filepath.Clean(cfg.TempPath)
	if !filepath.IsAbs(cleanStage) || !filepath.IsAbs(cleanTemp) {
		return nil, errors.New("staging path and temp path must be absolute")
	}
	if cleanStage == cleanTemp ||
		strings.HasPrefix(cleanTemp, cleanStage+string(os.PathSeparator)) ||
		strings.HasPrefix(cleanStage, cleanTemp+string(os.PathSeparator)) {
		return nil, errors.New("temp path must not equal or be nested inside staging path")
	}
	if cfg.MaxSizeBytes <= 0 {
		return nil, errors.New("max staging size must be positive")
	}
	maxConc := cfg.MaxConcurrent
	if maxConc <= 0 {
		maxConc = 2
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		stagingPath:      cleanStage,
		tempPath:         cleanTemp,
		maxSizeBytes:     cfg.MaxSizeBytes,
		minFreeBytes:     cfg.MinFreeBytes,
		maxFileSizeBytes: cfg.MaxFileSizeBytes,
		maxConcurrent:    maxConc,
		logger:           logger,
		activeTemps:      make(map[string]struct{}),
		sem:              make(chan struct{}, maxConc),
		now:              func() time.Time { return time.Now().UTC() },
	}, nil
}

// StagingPath returns the configured clean staging root directory.
func (m *Manager) StagingPath() string { return m.stagingPath }

// TempPath returns the configured clean temp root directory.
func (m *Manager) TempPath() string { return m.tempPath }

// MaxConcurrent returns the maximum number of simultaneous local staging writes allowed.
func (m *Manager) MaxConcurrent() int { return m.maxConcurrent }

// EnsureDirs creates staging and temp directories and verifies they reside on
// the same filesystem so os.Rename publishes atomically without EXDEV.
func (m *Manager) EnsureDirs() error {
	for _, dir := range []string{m.stagingPath, m.tempPath} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create staging directory %q: %w", dir, err)
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("lstat staging directory %q: %w", dir, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrSymlinkDetected, dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("staging path %q is not a directory", dir)
		}
	}
	same, err := sameFilesystem(m.stagingPath, m.tempPath)
	if err != nil {
		return fmt.Errorf("check staging filesystem: %w", err)
	}
	if !same {
		return fmt.Errorf("%w: %s vs %s", ErrCrossFilesystem, m.tempPath, m.stagingPath)
	}
	return nil
}

// ResolvePath safely resolves an R2 object key to its absolute local staging path
// while rejecting path traversal and checking prefix containment.
func (m *Manager) ResolvePath(prefix, objectKey string) (string, error) {
	if err := storage.ValidateKey(prefix, objectKey); err != nil {
		return "", err
	}
	full := filepath.Join(m.stagingPath, filepath.FromSlash(objectKey))
	cleanFull := filepath.Clean(full)
	if !strings.HasPrefix(cleanFull, m.stagingPath+string(os.PathSeparator)) {
		return "", storage.ErrInvalidKey
	}
	return cleanFull, nil
}

// StageToTemp streams bytes from r into a temp file outside the mergerfs-visible
// staging root, computes SHA-256 and MD5 inline, validates exact size and media
// magic bytes, checks storage capacity/free disk space, and fsyncs the temp file.
// The file remains hidden in TempPath until PublishTempFile moves it into
// StagingPath after R2 upload and verification complete.
func (m *Manager) StageToTemp(
	ctx context.Context,
	prefix, objectKey string,
	r io.Reader,
	declaredSize int64,
	declaredMIME string,
	allowedMIMEs map[string]struct{},
) (*StagedFile, error) {
	start := m.now()
	if declaredSize <= 0 {
		return nil, fmt.Errorf("%w: declared size must be positive", ErrSizeMismatch)
	}
	if m.maxFileSizeBytes > 0 && declaredSize > m.maxFileSizeBytes {
		return nil, fmt.Errorf("%w: declared size %d exceeds max %d", ErrSizeMismatch, declaredSize, m.maxFileSizeBytes)
	}

	destPath, err := m.ResolvePath(prefix, objectKey)
	if err != nil {
		return nil, err
	}

	// Acquire bounded concurrency slot without blocking forever if saturated.
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	default:
		return nil, ErrConcurrencyLimit
	}

	// Reserve staging capacity and verify free disk space.
	if err := m.reserve(ctx, declaredSize); err != nil {
		return nil, err
	}
	defer m.release(declaredSize)

	// Reject overwriting an existing staged file.
	if _, statErr := os.Lstat(destPath); statErr == nil {
		return nil, ErrAlreadyExists
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("check existing staged file: %w", statErr)
	}

	tempName := fmt.Sprintf(".stage-%s.part", uuid.NewString())
	tempPath := filepath.Join(m.tempPath, tempName)
	m.markTempActive(tempPath)
	defer m.unmarkTempActive(tempPath)

	// O_EXCL guarantees no symlink or filename collision inside tempPath.
	tmpFile, err := os.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("create staging temp file: %w", err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tempPath)
		}
	}()

	shaHash := sha256.New()
	md5Hash := md5.New()
	header := make([]byte, 0, magicByteHeaderLen)
	buf := make([]byte, streamBufSize)

	// Limit read to declaredSize+1 so oversized streams are rejected immediately.
	limited := io.LimitReader(r, declaredSize+1)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			_ = tmpFile.Close()
			return nil, err
		}
		n, readErr := limited.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if written+int64(n) > declaredSize {
				_ = tmpFile.Close()
				return nil, fmt.Errorf("%w: stream exceeds declared size %d", ErrSizeMismatch, declaredSize)
			}
			if len(header) < magicByteHeaderLen {
				take := magicByteHeaderLen - len(header)
				if take > n {
					take = n
				}
				header = append(header, chunk[:take]...)
			}
			if _, wErr := tmpFile.Write(chunk); wErr != nil {
				_ = tmpFile.Close()
				return nil, fmt.Errorf("write staging temp file: %w", wErr)
			}
			_, _ = shaHash.Write(chunk)
			_, _ = md5Hash.Write(chunk)
			written += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = tmpFile.Close()
			return nil, fmt.Errorf("read upload stream: %w", readErr)
		}
	}

	if written != declaredSize {
		_ = tmpFile.Close()
		return nil, fmt.Errorf("%w: received %d bytes, expected %d", ErrSizeMismatch, written, declaredSize)
	}

	detectedMIME := storage.DetectMediaMIME(header)
	if err := storage.ValidateMagicBytes(declaredMIME, header); err != nil {
		if detectedMIME != "" && sameMediaFamily(declaredMIME, detectedMIME) {
			if _, ok := allowedMIMEs[detectedMIME]; ok {
				m.logger.Warn("staged upload MIME differed from detected media signature; accepting allowed format",
					slog.String("object_key", objectKey),
					slog.String("declared_mime", declaredMIME),
					slog.String("detected_mime", detectedMIME),
				)
			} else {
				_ = tmpFile.Close()
				return nil, fmt.Errorf("%w: %v", ErrInvalidMedia, err)
			}
		} else {
			_ = tmpFile.Close()
			return nil, fmt.Errorf("%w: %v", ErrInvalidMedia, err)
		}
	}

	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return nil, fmt.Errorf("fsync staging temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return nil, fmt.Errorf("close staging temp file: %w", err)
	}
	cleanupTmp = false

	// Best-effort temp directory fsync so the pending file survives power loss.
	if dirF, err := os.Open(m.tempPath); err == nil {
		_ = dirF.Sync()
		_ = dirF.Close()
	}

	var modTime time.Time
	if fi, err := os.Lstat(tempPath); err == nil {
		modTime = fi.ModTime().UTC()
	} else {
		modTime = m.now()
	}

	return &StagedFile{
		ObjectKey:    objectKey,
		StagingPath:  tempPath,
		Size:         written,
		SHA256Hex:    hex.EncodeToString(shaHash.Sum(nil)),
		MD5Hex:       hex.EncodeToString(md5Hash.Sum(nil)),
		ModTime:      modTime,
		DetectedMIME: detectedMIME,
		Duration:     m.now().Sub(start),
	}, nil
}

// IsTempFile reports whether p is a file strictly contained inside TempPath.
func (m *Manager) IsTempFile(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	clean := filepath.Clean(p)
	return strings.HasPrefix(clean, m.tempPath+string(os.PathSeparator))
}

// IsStagedFile reports whether p is a file strictly contained inside StagingPath.
func (m *Manager) IsStagedFile(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	clean := filepath.Clean(p)
	return strings.HasPrefix(clean, m.stagingPath+string(os.PathSeparator))
}

// VerifyTempFile checks that tempPath is strictly inside TempPath, is a regular
// non-symlink file, and matches expectedSize.
func (m *Manager) VerifyTempFile(tempPath string, expectedSize int64) (os.FileInfo, error) {
	if !m.IsTempFile(tempPath) {
		return nil, fmt.Errorf("path %q is outside staging temp directory", tempPath)
	}
	clean := filepath.Clean(tempPath)
	if err := checkNoSymlinkChain(m.tempPath, clean); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(clean)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s", ErrSymlinkDetected, clean)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("temp path %q is not a regular file", clean)
	}
	if expectedSize > 0 && fi.Size() != expectedSize {
		return nil, fmt.Errorf("temp file size %d != expected %d", fi.Size(), expectedSize)
	}
	return fi, nil
}

// RemoveTempFile deletes a regular non-symlink file strictly inside TempPath.
func (m *Manager) RemoveTempFile(tempPath string) error {
	if !m.IsTempFile(tempPath) {
		return fmt.Errorf("refusing to delete path outside temp directory: %q", tempPath)
	}
	clean := filepath.Clean(tempPath)
	fi, err := os.Lstat(clean)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: refusing to delete symlink %s", ErrSymlinkDetected, clean)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing to delete non-regular file %s", clean)
	}
	return os.Remove(clean)
}

// PublishTempFile atomically moves a verified temp file from TempPath into
// StagingPath/<objectKey> so mergerfs exposes it to Immich.
// If StagingPath/<objectKey> already exists with the exact same size (e.g. crash
// recovery after rename), the duplicate temp file is removed idempotently.
func (m *Manager) PublishTempFile(prefix, objectKey, tempPath string, expectedSize int64) (string, time.Time, error) {
	if !m.IsTempFile(tempPath) {
		return "", time.Time{}, fmt.Errorf("source path %q is outside staging temp directory", tempPath)
	}
	destPath, err := m.ResolvePath(prefix, objectKey)
	if err != nil {
		return "", time.Time{}, err
	}
	cleanTemp := filepath.Clean(tempPath)

	// Safely create parent directories inside stagingPath, rejecting any symlink component.
	destDir := filepath.Dir(destPath)
	if err := ensureDirNoSymlink(m.stagingPath, destDir); err != nil {
		return "", time.Time{}, err
	}

	if existingFI, statErr := os.Lstat(destPath); statErr == nil {
		if existingFI.Mode()&os.ModeSymlink != 0 {
			return "", time.Time{}, fmt.Errorf("%w: %s", ErrSymlinkDetected, destPath)
		}
		if existingFI.Mode().IsRegular() && (expectedSize <= 0 || existingFI.Size() == expectedSize) {
			_ = m.RemoveTempFile(cleanTemp)
			return destPath, existingFI.ModTime().UTC(), nil
		}
		return "", time.Time{}, ErrAlreadyExists
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", time.Time{}, fmt.Errorf("check staged destination: %w", statErr)
	}

	if _, err := m.VerifyTempFile(cleanTemp, expectedSize); err != nil {
		return "", time.Time{}, err
	}

	if err := os.Rename(cleanTemp, destPath); err != nil {
		if errors.Is(err, syscall.EXDEV) {
			return "", time.Time{}, fmt.Errorf("%w: %v", ErrCrossFilesystem, err)
		}
		return "", time.Time{}, fmt.Errorf("atomic publish staged file: %w", err)
	}

	// Best-effort directory fsync so rename persists across abrupt power loss on Raspberry Pi.
	if dirF, err := os.Open(destDir); err == nil {
		_ = dirF.Sync()
		_ = dirF.Close()
	}

	var modTime time.Time
	if fi, err := os.Lstat(destPath); err == nil {
		modTime = fi.ModTime().UTC()
	} else {
		modTime = m.now()
	}
	return destPath, modTime, nil
}

// StageStream streams bytes from r into a temp file outside the mergerfs-visible
// staging root, computes SHA-256 and MD5 inline, validates exact size and media
// magic bytes, checks storage capacity/free disk space, fsyncs, and atomically
// renames the completed file into STAGING_PATH/<objectKey>.
func (m *Manager) StageStream(
	ctx context.Context,
	prefix, objectKey string,
	r io.Reader,
	declaredSize int64,
	declaredMIME string,
	allowedMIMEs map[string]struct{},
) (*StagedFile, error) {
	start := m.now()
	staged, err := m.StageToTemp(ctx, prefix, objectKey, r, declaredSize, declaredMIME, allowedMIMEs)
	if err != nil {
		return nil, err
	}
	destPath, modTime, pubErr := m.PublishTempFile(prefix, objectKey, staged.StagingPath, staged.Size)
	if pubErr != nil {
		_ = m.RemoveTempFile(staged.StagingPath)
		return nil, pubErr
	}
	staged.StagingPath = destPath
	staged.ModTime = modTime
	staged.Duration = m.now().Sub(start)
	return staged, nil
}

// VerifyStagedFile checks that a staged file exists, is a regular non-symlink file,
// and matches expectedSize.
func (m *Manager) VerifyStagedFile(prefix, objectKey string, expectedSize int64) (os.FileInfo, string, error) {
	fullPath, err := m.ResolvePath(prefix, objectKey)
	if err != nil {
		return nil, "", err
	}
	if err := checkNoSymlinkChain(m.stagingPath, fullPath); err != nil {
		return nil, "", err
	}
	fi, err := os.Lstat(fullPath)
	if err != nil {
		return nil, "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, "", fmt.Errorf("%w: %s", ErrSymlinkDetected, fullPath)
	}
	if !fi.Mode().IsRegular() {
		return nil, "", fmt.Errorf("staged path %q is not a regular file", fullPath)
	}
	if expectedSize > 0 && fi.Size() != expectedSize {
		return nil, "", fmt.Errorf("staged file size %d != expected %d", fi.Size(), expectedSize)
	}
	return fi, fullPath, nil
}

// RemoveStagedFile deletes ONLY the local staged file under StagingPath and prunes
// now-empty parent directories up to (never including) StagingPath.
// Never touches mergerfs or R2.
func (m *Manager) RemoveStagedFile(prefix, objectKey string) error {
	fullPath, err := m.ResolvePath(prefix, objectKey)
	if err != nil {
		return err
	}
	if err := checkNoSymlinkChain(m.stagingPath, filepath.Dir(fullPath)); err != nil {
		return err
	}
	fi, err := os.Lstat(fullPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lstat staged file for cleanup: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: refusing to delete symlink %s", ErrSymlinkDetected, fullPath)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing to delete non-regular file %s", fullPath)
	}
	if err := os.Remove(fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove staged file: %w", err)
	}
	pruneEmptyParents(m.stagingPath, filepath.Dir(fullPath))
	return nil
}

// CleanupOrphanedTempFiles removes stale temporary files in TempPath older than maxAge
// that are not currently being written by active uploads.
func (m *Manager) CleanupOrphanedTempFiles(maxAge time.Duration) (int, error) {
	return m.CleanupOrphanedTempFilesWithProtected(maxAge, nil)
}

// CleanupOrphanedTempFilesWithProtected removes stale temporary files in TempPath older
// than maxAge that are neither actively being written nor referenced in protectedPaths
// (e.g. pending/retrying uploads waiting to be uploaded to R2).
func (m *Manager) CleanupOrphanedTempFilesWithProtected(maxAge time.Duration, protectedPaths map[string]struct{}) (int, error) {
	entries, err := os.ReadDir(m.tempPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	cutoff := m.now().Add(-maxAge)
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, ".stage-") || !strings.HasSuffix(name, ".part") {
			continue
		}
		full := filepath.Clean(filepath.Join(m.tempPath, name))
		if m.isTempActive(full) {
			continue
		}
		if _, protected := protectedPaths[full]; protected {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().UTC().After(cutoff) {
			continue
		}
		if err := os.Remove(full); err == nil {
			removed++
		}
	}
	return removed, nil
}

// Stats walks the local staging and temp directories and queries free filesystem space.
func (m *Manager) Stats(ctx context.Context) Stats {
	st := Stats{
		MaxBytes:     m.maxSizeBytes,
		MinFreeBytes: m.minFreeBytes,
		Healthy:      true,
	}
	used, files, err := walkDirBytes(ctx, m.stagingPath)
	if err != nil {
		st.Healthy = false
		st.UnhealthyReason = fmt.Sprintf("staging directory unreadable: %v", err)
		return st
	}
	tempBytes, tempFiles, err := walkDirBytes(ctx, m.tempPath)
	if err != nil {
		st.Healthy = false
		st.UnhealthyReason = fmt.Sprintf("staging temp directory unreadable: %v", err)
		return st
	}
	free, err := freeDiskBytes(m.stagingPath)
	if err != nil {
		st.Healthy = false
		st.UnhealthyReason = fmt.Sprintf("failed to inspect free disk space: %v", err)
		return st
	}
	st.UsedBytes = used + tempBytes
	st.FileCount = files
	st.TempFileCount = tempFiles
	st.FreeBytes = free

	same, err := sameFilesystem(m.stagingPath, m.tempPath)
	if err != nil || !same {
		st.Healthy = false
		st.UnhealthyReason = "temp and staging directories are not on the same filesystem"
		return st
	}
	if m.minFreeBytes > 0 && free < m.minFreeBytes {
		st.Healthy = false
		st.UnhealthyReason = fmt.Sprintf("free disk space %d bytes below threshold %d bytes", free, m.minFreeBytes)
		return st
	}
	if st.UsedBytes >= m.maxSizeBytes {
		st.Healthy = false
		st.UnhealthyReason = fmt.Sprintf("staging usage %d bytes reached limit %d bytes", st.UsedBytes, m.maxSizeBytes)
		return st
	}
	return st
}

// ListStagedFiles returns relative object keys currently present in StagingPath (for orphan reporting).
func (m *Manager) ListStagedFiles(ctx context.Context) ([]string, error) {
	var keys []string
	err := filepath.WalkDir(m.stagingPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, relErr := filepath.Rel(m.stagingPath, p)
		if relErr != nil {
			return nil
		}
		keys = append(keys, filepath.ToSlash(rel))
		return nil
	})
	return keys, err
}

func (m *Manager) reserve(ctx context.Context, size int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	used, _, err := walkDirBytes(ctx, m.stagingPath)
	if err != nil {
		return fmt.Errorf("measure staging usage: %w", err)
	}
	tempUsed, _, err := walkDirBytes(ctx, m.tempPath)
	if err != nil {
		return fmt.Errorf("measure staging temp usage: %w", err)
	}
	if used+tempUsed+m.reservedBytes+size > m.maxSizeBytes {
		return fmt.Errorf("%w: used=%d reserved=%d incoming=%d max=%d",
			ErrCapacityExceeded, used+tempUsed, m.reservedBytes, size, m.maxSizeBytes)
	}
	free, err := freeDiskBytes(m.stagingPath)
	if err != nil {
		return fmt.Errorf("check free disk space: %w", err)
	}
	if m.minFreeBytes > 0 && free-m.reservedBytes-size < m.minFreeBytes {
		return fmt.Errorf("%w: free=%d reserved=%d incoming=%d min_free=%d",
			ErrCapacityExceeded, free, m.reservedBytes, size, m.minFreeBytes)
	}
	m.reservedBytes += size
	return nil
}

func (m *Manager) release(size int64) {
	m.mu.Lock()
	m.reservedBytes -= size
	if m.reservedBytes < 0 {
		m.reservedBytes = 0
	}
	m.mu.Unlock()
}

func (m *Manager) markTempActive(p string) {
	m.mu.Lock()
	m.activeTemps[p] = struct{}{}
	m.mu.Unlock()
}

func (m *Manager) unmarkTempActive(p string) {
	m.mu.Lock()
	delete(m.activeTemps, p)
	m.mu.Unlock()
}

func (m *Manager) isTempActive(p string) bool {
	m.mu.Lock()
	_, ok := m.activeTemps[p]
	m.mu.Unlock()
	return ok
}

func walkDirBytes(ctx context.Context, root string) (int64, int64, error) {
	var totalBytes, count int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		if info.Mode().IsRegular() {
			totalBytes += info.Size()
			count++
		}
		return nil
	})
	return totalBytes, count, err
}

func ensureDirNoSymlink(root, target string) error {
	cleanRoot := filepath.Clean(root)
	cleanTarget := filepath.Clean(target)
	if cleanTarget == cleanRoot {
		return checkNoSymlinkChain(cleanRoot, cleanRoot)
	}
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return storage.ErrInvalidKey
	}
	cur := cleanRoot
	for _, seg := range strings.Split(rel, string(os.PathSeparator)) {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return storage.ErrInvalidKey
		}
		cur = filepath.Join(cur, seg)
		info, lErr := os.Lstat(cur)
		if errors.Is(lErr, os.ErrNotExist) {
			if mkErr := os.Mkdir(cur, 0o755); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return fmt.Errorf("create staging subdir %q: %w", seg, mkErr)
			}
			info, lErr = os.Lstat(cur)
			if lErr != nil {
				return lErr
			}
		} else if lErr != nil {
			return lErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrSymlinkDetected, cur)
		}
		if !info.IsDir() {
			return fmt.Errorf("staging path segment %q is not a directory", seg)
		}
	}
	return nil
}

func checkNoSymlinkChain(root, target string) error {
	cleanRoot := filepath.Clean(root)
	cleanTarget := filepath.Clean(target)
	if info, err := os.Lstat(cleanRoot); err != nil {
		return err
	} else if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrSymlinkDetected, cleanRoot)
	}
	if cleanTarget == cleanRoot {
		return nil
	}
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return storage.ErrInvalidKey
	}
	cur := cleanRoot
	for _, seg := range strings.Split(rel, string(os.PathSeparator)) {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrSymlinkDetected, cur)
		}
	}
	return nil
}

func pruneEmptyParents(root, dir string) {
	cleanRoot := filepath.Clean(root)
	cur := filepath.Clean(dir)
	for cur != cleanRoot && strings.HasPrefix(cur, cleanRoot+string(os.PathSeparator)) {
		if err := os.Remove(cur); err != nil {
			// Stop as soon as directory is non-empty or cannot be removed.
			return
		}
		cur = filepath.Dir(cur)
	}
}

func sameMediaFamily(a, b string) bool {
	famA, _, okA := strings.Cut(strings.ToLower(strings.TrimSpace(a)), "/")
	famB, _, okB := strings.Cut(strings.ToLower(strings.TrimSpace(b)), "/")
	return okA && okB && famA != "" && famA == famB
}
