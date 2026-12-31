package staging

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testJPEGBytes(size int) []byte {
	base := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01}
	if size <= len(base) {
		return base[:size]
	}
	out := make([]byte, size)
	copy(out, base)
	for i := len(base); i < size; i++ {
		out[i] = byte(i % 251)
	}
	return out
}

func newTestManager(t *testing.T, maxSize int64, maxConc int) (*Manager, string, string) {
	t.Helper()
	root := t.TempDir()
	stageDir := filepath.Join(root, "staging")
	tempDir := filepath.Join(root, "tmp")
	mgr, err := NewManager(Config{
		StagingPath:      stageDir,
		TempPath:         tempDir,
		MaxSizeBytes:     maxSize,
		MinFreeBytes:     0,
		MaxFileSizeBytes: maxSize,
		MaxConcurrent:    maxConc,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	if err := mgr.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs failed: %v", err)
	}
	return mgr, stageDir, tempDir
}

func TestStageStreamAtomicPublishAndCleanup(t *testing.T) {
	mgr, stageDir, tempDir := newTestManager(t, 1024*1024, 2)
	allowed := map[string]struct{}{"image/jpeg": {}}
	data := testJPEGBytes(4096)
	sum := sha256.Sum256(data)
	wantSHA := hex.EncodeToString(sum[:])

	sf, err := mgr.StageStream(
		context.Background(),
		"",
		"personal/2026/12/IMG_001.jpg",
		bytes.NewReader(data),
		int64(len(data)),
		"image/jpeg",
		allowed,
	)
	if err != nil {
		t.Fatalf("StageStream failed: %v", err)
	}
	if sf.SHA256Hex != wantSHA {
		t.Fatalf("sha256 mismatch: got %s want %s", sf.SHA256Hex, wantSHA)
	}
	if sf.Size != int64(len(data)) {
		t.Fatalf("size mismatch: got %d want %d", sf.Size, len(data))
	}

	// Verify temp dir has zero leftover files.
	tmpEntries, err := os.ReadDir(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(tmpEntries) != 0 {
		t.Fatalf("expected empty temp dir after atomic rename, got %d entries", len(tmpEntries))
	}

	// Verify staged file exists at exact relative path matching object key.
	got, err := os.ReadFile(filepath.Join(stageDir, "personal/2026/12/IMG_001.jpg"))
	if err != nil {
		t.Fatalf("read staged file failed: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("staged file bytes do not match input")
	}

	// Duplicate write must fail with ErrAlreadyExists (no overwrite).
	if _, err := mgr.StageStream(
		context.Background(),
		"",
		"personal/2026/12/IMG_001.jpg",
		bytes.NewReader(data),
		int64(len(data)),
		"image/jpeg",
		allowed,
	); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("expected ErrAlreadyExists, got %v", err)
	}

	// Safe removal must remove file and prune empty parent directories without removing staging root.
	if err := mgr.RemoveStagedFile("", "personal/2026/12/IMG_001.jpg"); err != nil {
		t.Fatalf("RemoveStagedFile failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stageDir, "personal")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected empty parent directory pruned, stat err=%v", err)
	}
	if _, err := os.Stat(stageDir); err != nil {
		t.Fatalf("staging root must still exist: %v", err)
	}
}

func TestStageStreamValidationAndSafety(t *testing.T) {
	mgr, stageDir, tempDir := newTestManager(t, 2048, 1)
	allowed := map[string]struct{}{"image/jpeg": {}}

	// Path traversal rejected.
	if _, err := mgr.StageStream(context.Background(), "", "../escape.jpg", bytes.NewReader(testJPEGBytes(16)), 16, "image/jpeg", allowed); err == nil {
		t.Fatalf("expected traversal rejection")
	}

	// Invalid magic bytes rejected and temp file removed.
	badData := []byte("not-a-valid-image-payload")
	if _, err := mgr.StageStream(context.Background(), "", "2026/12/bad.jpg", bytes.NewReader(badData), int64(len(badData)), "image/jpeg", allowed); !errors.Is(err, ErrInvalidMedia) {
		t.Fatalf("expected ErrInvalidMedia, got %v", err)
	}
	tmpEntries, _ := os.ReadDir(tempDir)
	if len(tmpEntries) != 0 {
		t.Fatalf("expected no temp file after invalid media rejection")
	}

	// Size mismatch rejected.
	if _, err := mgr.StageStream(context.Background(), "", "2026/12/short.jpg", bytes.NewReader(testJPEGBytes(20)), 40, "image/jpeg", allowed); !errors.Is(err, ErrSizeMismatch) {
		t.Fatalf("expected ErrSizeMismatch, got %v", err)
	}

	// Staging quota exhausted rejected.
	big := testJPEGBytes(4096)
	if _, err := mgr.StageStream(context.Background(), "", "2026/12/big.jpg", bytes.NewReader(big), int64(len(big)), "image/jpeg", allowed); !errors.Is(err, ErrSizeMismatch) && !errors.Is(err, ErrCapacityExceeded) {
		t.Fatalf("expected size/capacity rejection, got %v", err)
	}

	// Symlink directory attack rejected.
	outside := t.TempDir()
	symLinkDir := filepath.Join(stageDir, "sym")
	if err := os.Symlink(outside, symLinkDir); err != nil {
		t.Fatal(err)
	}
	data := testJPEGBytes(32)
	if _, err := mgr.StageStream(context.Background(), "", "sym/photo.jpg", bytes.NewReader(data), int64(len(data)), "image/jpeg", allowed); !errors.Is(err, ErrSymlinkDetected) {
		t.Fatalf("expected ErrSymlinkDetected, got %v", err)
	}
}

func TestStageCapacityAndOrphanCleanup(t *testing.T) {
	mgr, _, tempDir := newTestManager(t, 1024, 2)
	allowed := map[string]struct{}{"image/jpeg": {}}

	// Stage 600 bytes -> succeeds.
	d1 := testJPEGBytes(600)
	if _, err := mgr.StageStream(context.Background(), "", "2026/12/a.jpg", bytes.NewReader(d1), int64(len(d1)), "image/jpeg", allowed); err != nil {
		t.Fatalf("first stage failed: %v", err)
	}
	// Stage another 600 bytes -> exceeds 1024 byte max staging limit.
	d2 := testJPEGBytes(600)
	if _, err := mgr.StageStream(context.Background(), "", "2026/12/b.jpg", bytes.NewReader(d2), int64(len(d2)), "image/jpeg", allowed); !errors.Is(err, ErrCapacityExceeded) {
		t.Fatalf("expected ErrCapacityExceeded, got %v", err)
	}

	// Create one old orphan temp file and one fresh temp file.
	oldTmp := filepath.Join(tempDir, ".stage-old.part")
	freshTmp := filepath.Join(tempDir, ".stage-fresh.part")
	if err := os.WriteFile(oldTmp, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(freshTmp, []byte("fresh"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(oldTmp, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	removed, err := mgr.CleanupOrphanedTempFiles(30 * time.Minute)
	if err != nil {
		t.Fatalf("CleanupOrphanedTempFiles failed: %v", err)
	}
	if removed != 1 {
		t.Fatalf("expected 1 orphan removed, got %d", removed)
	}
	if _, err := os.Stat(freshTmp); err != nil {
		t.Fatalf("fresh temp file should not have been removed: %v", err)
	}
}
