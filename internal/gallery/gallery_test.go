package gallery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"photo-vault/internal/store"
)

func writeFakeMountInfo(t *testing.T, mountDir, fsType, source string) string {
	t.Helper()
	escapedMount := strings.ReplaceAll(mountDir, " ", `\040`)
	escapedSource := strings.ReplaceAll(source, " ", `\040`)
	line := "101 25 0:55 / " + escapedMount + " ro,nosuid,nodev,relatime shared:42 - " + fsType + " " + escapedSource + " rw,user_id=0,group_id=0\n"
	p := filepath.Join(t.TempDir(), "mountinfo")
	if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRcloneClient(t *testing.T) {
	mountDir := t.TempDir()
	imgPath := filepath.Join(mountDir, "2026", "12")
	if err := os.MkdirAll(imgPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imgPath, "test.jpg"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	mountInfoFile := writeFakeMountInfo(t, mountDir, "fuse.rclone", "r2:galleries")

	var (
		statsBody   map[string]any
		forgetBody  map[string]any
		refreshBody map[string]any
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "rcuser" || pass != "rcpass" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/rc/noop":
			_, _ = w.Write([]byte(`{}`))
		case "/mount/listmounts":
			// Simulate CLI/systemd-created mount where mount/listmounts returns empty.
			_, _ = w.Write([]byte(`{"mountPoints":[]}`))
		case "/vfs/list":
			_, _ = w.Write([]byte(`{"vfses":["r2:galleries"]}`))
		case "/vfs/stats":
			_ = json.NewDecoder(r.Body).Decode(&statsBody)
			_, _ = w.Write([]byte(`{"fs":"r2:galleries","metadataCache":{"dirs":3,"files":219},"opt":{"ReadOnly":true,"DirCacheTime":60000000000}}`))
		case "/vfs/forget":
			_ = json.NewDecoder(r.Body).Decode(&forgetBody)
			_, _ = w.Write([]byte(`{"forgotten":["2026/12"]}`))
		case "/vfs/refresh":
			_ = json.NewDecoder(r.Body).Decode(&refreshBody)
			_, _ = w.Write([]byte(`{"result":{"2026/12":"OK"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	client := NewRcloneClient(RcloneConfig{
		BaseURL:       ts.URL,
		Username:      "rcuser",
		Password:      "rcpass",
		MountPath:     mountDir,
		VFSName:       "r2:galleries",
		R2Prefix:      "galleries/personal/",
		MountInfoPath: mountInfoFile,
	})

	ctx := context.Background()
	if err := client.CheckAvailable(ctx); err != nil {
		t.Fatalf("CheckAvailable failed with empty mount/listmounts: %v", err)
	}
	if statsBody["fs"] != "r2:galleries" {
		t.Fatalf("expected vfs/stats fs=r2:galleries, got %v", statsBody)
	}
	if err := client.Forget(ctx, []string{"galleries/personal/2026/12/test.jpg"}); err != nil {
		t.Fatalf("Forget failed: %v", err)
	}
	if forgetBody["fs"] != "r2:galleries" || forgetBody["dir"] != "2026/12" {
		t.Fatalf("expected fs=r2:galleries and dir=2026/12, got %v", forgetBody)
	}
	if err := client.Refresh(ctx, []string{"galleries/personal/2026/12/test.jpg"}); err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if refreshBody["fs"] != "r2:galleries" || refreshBody["dir"] != "2026/12" {
		t.Fatalf("unexpected vfs/refresh body: %v", refreshBody)
	}
	if _, hasRecursive := refreshBody["recursive"]; hasRecursive {
		t.Fatalf("expected targeted vfs/refresh to omit recursive, got %v", refreshBody)
	}
	if err := client.ConfirmPathState(ctx, "galleries/personal/2026/12/test.jpg", true); err != nil {
		t.Fatalf("ConfirmPathState exists failed: %v", err)
	}
	if err := client.ConfirmPathState(ctx, "galleries/personal/2026/12/missing.jpg", false); err != nil {
		t.Fatalf("ConfirmPathState absent failed: %v", err)
	}
}

func TestRcloneVFSSelectionAndHealthErrors(t *testing.T) {
	mountDir := t.TempDir()
	healthyMountInfo := writeFakeMountInfo(t, mountDir, "fuse.rclone", "r2:galleries")
	emptyMountInfo := filepath.Join(t.TempDir(), "mountinfo")
	if err := os.WriteFile(emptyMountInfo, []byte("25 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name          string
		vfsListJSON   string
		statsStatus   int
		statsJSON     string
		cfgVFSName    string
		mountPath     string
		mountInfoFile string
		wantErr       string
		wantStatsFS   string
	}{
		{
			name:          "single VFS auto-selected when RCLONE_VFS_NAME empty",
			vfsListJSON:   `{"vfses":["r2:galleries"]}`,
			statsStatus:   http.StatusOK,
			statsJSON:     `{"fs":"r2:galleries","metadataCache":{"dirs":3,"files":219},"opt":{"ReadOnly":true,"DirCacheTime":60000000000}}`,
			mountPath:     mountDir,
			mountInfoFile: healthyMountInfo,
			wantStatsFS:   "r2:galleries",
		},
		{
			name:          "explicit VFS selected among multiple instances",
			vfsListJSON:   `{"vfses":["r2:other","r2:galleries"]}`,
			statsStatus:   http.StatusOK,
			statsJSON:     `{"fs":"r2:galleries","opt":{"ReadOnly":true}}`,
			cfgVFSName:    "r2:galleries",
			mountPath:     mountDir,
			mountInfoFile: healthyMountInfo,
			wantStatsFS:   "r2:galleries",
		},
		{
			name:          "multiple VFS instances rejected without explicit name",
			vfsListJSON:   `{"vfses":["r2:galleries","r2:backups"]}`,
			statsStatus:   http.StatusOK,
			statsJSON:     `{}`,
			mountPath:     mountDir,
			mountInfoFile: healthyMountInfo,
			wantErr:       "multiple rclone VFS instances",
		},
		{
			name:          "expected VFS missing",
			vfsListJSON:   `{"vfses":["r2:other"]}`,
			statsStatus:   http.StatusOK,
			statsJSON:     `{}`,
			cfgVFSName:    "r2:galleries",
			mountPath:     mountDir,
			mountInfoFile: healthyMountInfo,
			wantErr:       `expected rclone VFS "r2:galleries" not found`,
		},
		{
			name:          "no active VFS instances",
			vfsListJSON:   `{"vfses":[]}`,
			statsStatus:   http.StatusOK,
			statsJSON:     `{}`,
			mountPath:     mountDir,
			mountInfoFile: healthyMountInfo,
			wantErr:       "no active VFS instances",
		},
		{
			name:          "vfs/stats failure",
			vfsListJSON:   `{"vfses":["r2:galleries"]}`,
			statsStatus:   http.StatusInternalServerError,
			statsJSON:     `{"error":"vfs error"}`,
			cfgVFSName:    "r2:galleries",
			mountPath:     mountDir,
			mountInfoFile: healthyMountInfo,
			wantErr:       "vfs error",
		},
		{
			name:          "mount path not present in mountinfo",
			vfsListJSON:   `{"vfses":["r2:galleries"]}`,
			statsStatus:   http.StatusOK,
			statsJSON:     `{"fs":"r2:galleries"}`,
			cfgVFSName:    "r2:galleries",
			mountPath:     mountDir,
			mountInfoFile: emptyMountInfo,
			wantErr:       "not an active mount",
		},
		{
			name:          "mount path directory inaccessible",
			vfsListJSON:   `{"vfses":["r2:galleries"]}`,
			statsStatus:   http.StatusOK,
			statsJSON:     `{"fs":"r2:galleries"}`,
			cfgVFSName:    "r2:galleries",
			mountPath:     filepath.Join(t.TempDir(), "does-not-exist"),
			mountInfoFile: "",
			wantErr:       "not an active mount",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotStatsFS string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/rc/noop":
					_, _ = w.Write([]byte(`{}`))
				case "/mount/listmounts":
					_, _ = w.Write([]byte(`{"mountPoints":[]}`))
				case "/vfs/list":
					_, _ = w.Write([]byte(tc.vfsListJSON))
				case "/vfs/stats":
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					gotStatsFS, _ = body["fs"].(string)
					w.WriteHeader(tc.statsStatus)
					_, _ = w.Write([]byte(tc.statsJSON))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer ts.Close()

			mi := tc.mountInfoFile
			if mi == "" {
				mi = writeFakeMountInfo(t, tc.mountPath, "fuse.rclone", "r2:galleries")
				if tc.name == "mount path directory inaccessible" {
					mi = emptyMountInfo
				}
			}

			client := NewRcloneClient(RcloneConfig{
				BaseURL:       ts.URL,
				MountPath:     tc.mountPath,
				VFSName:       tc.cfgVFSName,
				MountInfoPath: mi,
			})

			err := client.CheckAvailable(context.Background())
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantStatsFS != "" && gotStatsFS != tc.wantStatsFS {
				t.Fatalf("expected vfs/stats fs=%q, got %q", tc.wantStatsFS, gotStatsFS)
			}
		})
	}
}

func TestRcloneAccessibilityTimeoutAndUnreadableDir(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "missing")
	mountInfo := writeFakeMountInfo(t, missingDir, "fuse.rclone", "r2:galleries")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rc/noop":
			_, _ = w.Write([]byte(`{}`))
		case "/mount/listmounts":
			_, _ = w.Write([]byte(`{"mountPoints":[]}`))
		case "/vfs/list":
			_, _ = w.Write([]byte(`{"vfses":["r2:galleries"]}`))
		case "/vfs/stats":
			_, _ = w.Write([]byte(`{"fs":"r2:galleries"}`))
		}
	}))
	defer ts.Close()

	client := NewRcloneClient(RcloneConfig{
		BaseURL:        ts.URL,
		MountPath:      missingDir,
		VFSName:        "r2:galleries",
		MountInfoPath:  mountInfo,
		FSCheckTimeout: 50 * time.Millisecond,
	})
	if err := client.CheckAvailable(context.Background()); err == nil || !strings.Contains(err.Error(), "stat rclone mount path") {
		t.Fatalf("expected stat error for missing mounted path, got %v", err)
	}

	err := runWithTimeout(context.Background(), 30*time.Millisecond, func() error {
		time.Sleep(250 * time.Millisecond)
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestParseMountInfoEscapesAndStackedMounts(t *testing.T) {
	raw := strings.Join([]string{
		"25 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw",
		`90 25 0:50 / /mnt/immich\040r2 ro,nosuid shared:40 - fuse.rclone r2:old rw`,
		`91 90 0:51 / /mnt/immich\040r2 ro,nosuid shared:41 - fuse.rclone r2:galleries rw`,
	}, "\n")
	entries, err := parseMountInfo(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("parseMountInfo failed: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(entries))
	}
	if entries[2].MountPoint != "/mnt/immich r2" || entries[2].FSType != "fuse.rclone" || entries[2].Source != "r2:galleries" {
		t.Fatalf("unexpected last entry: %+v", entries[2])
	}
}

func TestWorkerBlocksScanWhenUnhealthyAndRecoversPersistedFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed SQLite with a previously failed automatic gallery sync state (simulating restart after fix).
	past := time.Now().UTC().Add(-10 * time.Second)
	if err := st.SaveGallerySyncState(ctx, store.GallerySyncState{
		Pending:             true,
		PendingReason:       "upload",
		LastScanRequestedAt: &past,
		LastError:           "rclone reports no active mount points",
		ConsecutiveFailures: 3,
		NextAttemptAt:       &past,
		UpdatedAt:           past,
	}); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rc := &fakeRclone{availableErr: errors.New("mount unavailable")}
	im := &fakeImmich{}

	w := NewWorker(st, rc, im, logger, 50*time.Millisecond)
	w.SetRetryBounds(40*time.Millisecond, 100*time.Millisecond)
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// While unhealthy, Immich scan must NOT run.
	waitFor(t, 2*time.Second, func() bool {
		return w.Status().ConsecutiveFailures >= 4
	})
	if im.scanCalls.Load() != 0 {
		t.Fatalf("expected 0 immich scans while mount unhealthy, got %d", im.scanCalls.Load())
	}

	// Once mount becomes healthy, previously failed request recovers automatically.
	rc.setAvailableErr(nil)
	waitFor(t, 2*time.Second, func() bool {
		s := w.Status()
		return im.scanCalls.Load() == 1 && !s.Pending && s.ConsecutiveFailures == 0 && s.LastError == "" && s.LastScanCompletedAt != nil
	})

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	w.Stop(stopCtx)
}

func TestImmichClient(t *testing.T) {
	var scanCalled atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "secret-api-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/libraries/lib-1/scan":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			scanCalled.Store(true)
			w.WriteHeader(http.StatusNoContent)
		case "/api/jobs":
			_, _ = w.Write([]byte(`{"library":{"jobCounts":{"active":1,"waiting":0}}}`))
		case "/api/libraries/lib-1/statistics":
			_, _ = w.Write([]byte(`{"photos":10,"videos":2,"total":12,"usage":4096}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	client := NewImmichClient(ImmichConfig{
		BaseURL:   ts.URL,
		APIKey:    "secret-api-key",
		LibraryID: "lib-1",
	})

	ctx := context.Background()
	running, supported, err := client.IsLibraryScanRunning(ctx)
	if err != nil || !supported || !running {
		t.Fatalf("expected running=true supported=true err=nil, got %v %v %v", running, supported, err)
	}
	if err := client.ScanLibrary(ctx); err != nil {
		t.Fatalf("ScanLibrary failed: %v", err)
	}
	if !scanCalled.Load() {
		t.Fatalf("expected scan endpoint to be called")
	}
	stats, err := client.GetLibraryStatistics(ctx)
	if err != nil || stats.Total != 12 {
		t.Fatalf("unexpected stats: %+v err=%v", stats, err)
	}
}

type fakeRclone struct {
	mu           sync.Mutex
	availableErr error
	refreshErr   error
	forgetErr    error
	confirmErr   error
	forgetCalls  atomic.Int32
	refreshCalls atomic.Int32
	lastRefresh  []string
}

func (f *fakeRclone) setAvailableErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.availableErr = err
}

func (f *fakeRclone) CheckAvailable(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.availableErr
}
func (f *fakeRclone) Forget(context.Context, []string) error {
	f.forgetCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.forgetErr
}
func (f *fakeRclone) Refresh(_ context.Context, keys []string) error {
	f.refreshCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastRefresh = append([]string(nil), keys...)
	return f.refreshErr
}
func (f *fakeRclone) ConfirmPathState(context.Context, string, bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.confirmErr
}

type fakeImmich struct {
	scanErr   error
	scanCalls atomic.Int32
}

func (f *fakeImmich) ScanLibrary(context.Context) error {
	f.scanCalls.Add(1)
	return f.scanErr
}
func (f *fakeImmich) IsLibraryScanRunning(context.Context) (bool, bool, error) {
	return false, false, nil
}

func TestWorkerDebounceCoalesceAndRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rc := &fakeRclone{}
	im := &fakeImmich{}

	w := NewWorker(st, rc, im, logger, 80*time.Millisecond)
	w.SetRetryBounds(50*time.Millisecond, 200*time.Millisecond)
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// Multiple rapid requests should coalesce into a single scan.
	_ = w.RequestSync(ctx, "upload", []string{"galleries/personal/2026/12/a.jpg"})
	time.Sleep(20 * time.Millisecond)
	_ = w.RequestSync(ctx, "upload", []string{"galleries/personal/2026/12/b.jpg"})
	time.Sleep(20 * time.Millisecond)
	_ = w.RequestSync(ctx, "upload", []string{"galleries/personal/2026/12/c.jpg"})

	waitFor(t, 2*time.Second, func() bool {
		return im.scanCalls.Load() == 1 && !w.Status().Pending
	})

	// Retry on transient error for non-manual sync.
	rc.setAvailableErr(errors.New("mount temporarily offline"))
	_ = w.RequestSync(ctx, "upload", []string{"galleries/personal/2026/12/d.jpg"})
	waitFor(t, 2*time.Second, func() bool {
		return w.Status().ConsecutiveFailures >= 1
	})

	rc.setAvailableErr(nil)
	waitFor(t, 2*time.Second, func() bool {
		return im.scanCalls.Load() >= 2 && !w.Status().Pending && w.Status().ConsecutiveFailures == 0
	})

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	w.Stop(stopCtx)
}

func TestWorkerDoesNotDeadlockOnStaleMissingPath(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Simulate a deleted/missing object stuck in affected_paths after 11 failed attempts.
	past := time.Now().UTC().Add(-10 * time.Second)
	if err := st.SaveGallerySyncState(ctx, store.GallerySyncState{
		Pending:             true,
		PendingReason:       "upload",
		AffectedPaths:       []string{"HebahP/deleted-photo.jpg"},
		LastScanRequestedAt: &past,
		LastError:           "expected object to be visible in mount: no such file or directory",
		ConsecutiveFailures: 11,
		NextAttemptAt:       &past,
		UpdatedAt:           past,
	}); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rc := &fakeRclone{confirmErr: os.ErrNotExist}
	im := &fakeImmich{}

	w := NewWorker(st, rc, im, logger, 50*time.Millisecond)
	w.SetRetryBounds(40*time.Millisecond, 100*time.Millisecond)
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}

	waitFor(t, 2*time.Second, func() bool {
		s := w.Status()
		return im.scanCalls.Load() == 1 && !s.Pending && s.ConsecutiveFailures == 0 && s.LastError == ""
	})

	persisted, err := st.GetGallerySyncState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted.AffectedPaths) != 0 {
		t.Fatalf("expected affected_paths cleared after recovery, got %v", persisted.AffectedPaths)
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	w.Stop(stopCtx)
}

func TestImmichClientAndWorkerAlbumSync(t *testing.T) {
	var (
		mu             sync.Mutex
		createdAlbums  []string
		addedByAlbumID = make(map[string][]string)
		searchAttempts atomic.Int32
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/libraries/lib-1/scan":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs":
			_, _ = w.Write([]byte(`{"library":{"jobCounts":{"active":0,"waiting":0,"delayed":0}}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/albums":
			_, _ = w.Write([]byte(`[{"id":"alb-existing","albumName":"Family"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/albums":
			var body struct {
				AlbumName string `json:"albumName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			createdAlbums = append(createdAlbums, body.AlbumName)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"id":"alb-new","albumName":"` + body.AlbumName + `"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/search/metadata":
			var body struct {
				OriginalFileName string `json:"originalFileName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			attempt := searchAttempts.Add(1)
			if body.OriginalFileName == "u2-beach.jpg" && attempt == 1 {
				// Simulate Immich not having indexed the file on the first attempt.
				_, _ = w.Write([]byte(`{"assets":{"items":[]}}`))
				return
			}
			if body.OriginalFileName == "u1-home.jpg" {
				_, _ = w.Write([]byte(`{"assets":{"items":[{"id":"asset-1","originalFileName":"u1-home.jpg","originalPath":"/mnt/r2/galleries/personal/Family/u1-home.jpg"}]}}`))
				return
			}
			if body.OriginalFileName == "u2-beach.jpg" {
				_, _ = w.Write([]byte(`{"assets":{"items":[{"id":"asset-2","originalFileName":"u2-beach.jpg","originalPath":"/mnt/r2/galleries/personal/Trips/Goa/u2-beach.jpg"}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"assets":{"items":[]}}`))
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/albums/") && strings.HasSuffix(r.URL.Path, "/assets"):
			albumID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/albums/"), "/assets")
			var body struct {
				IDs []string `json:"ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			addedByAlbumID[albumID] = append(addedByAlbumID[albumID], body.IDs...)
			mu.Unlock()
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rc := &fakeRclone{}
	im := NewImmichClient(ImmichConfig{
		BaseURL:   ts.URL,
		APIKey:    "secret",
		LibraryID: "lib-1",
	})

	w := NewWorker(st, rc, im, logger, 0)
	w.SetR2Prefix("galleries/personal/")
	w.SetAlbumSyncDelays([]time.Duration{0, 20 * time.Millisecond})
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}

	keys := []string{
		"galleries/personal/2026/12/u0-default.jpg", // should be skipped (YYYY/MM)
		"galleries/personal/Family/u1-home.jpg",
		"galleries/personal/Trips/Goa/u2-beach.jpg",
	}
	if err := w.RequestSync(ctx, "upload", keys); err != nil {
		t.Fatal(err)
	}

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(addedByAlbumID["alb-existing"]) == 1 && len(addedByAlbumID["alb-new"]) == 1
	})

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	w.Stop(stopCtx)

	mu.Lock()
	defer mu.Unlock()
	if len(createdAlbums) != 1 || createdAlbums[0] != "Trips/Goa" {
		t.Fatalf("expected only Trips/Goa album created, got %v", createdAlbums)
	}
	if addedByAlbumID["alb-existing"][0] != "asset-1" {
		t.Fatalf("unexpected existing album assets: %v", addedByAlbumID["alb-existing"])
	}
	if addedByAlbumID["alb-new"][0] != "asset-2" {
		t.Fatalf("unexpected new album assets: %v", addedByAlbumID["alb-new"])
	}
}

func TestAlbumSyncConcurrentBatchesNoDuplicateAlbum(t *testing.T) {
	var (
		mu             sync.Mutex
		albums         []ImmichAlbum
		createdAlbums  []string
		addedByAlbumID = make(map[string]map[string]struct{})
		nextAlbumNum   int
		inFlightAdd    atomic.Int32
		maxInFlightAdd atomic.Int32
		albumCreatedAt atomic.Bool
		searchSawAlbum atomic.Bool
		firstSearch    atomic.Bool
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/albums":
			time.Sleep(15 * time.Millisecond)
			mu.Lock()
			snapshot := append([]ImmichAlbum(nil), albums...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(snapshot)
		case r.Method == http.MethodPost && r.URL.Path == "/api/albums":
			var body struct {
				AlbumName string `json:"albumName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			time.Sleep(25 * time.Millisecond)
			mu.Lock()
			nextAlbumNum++
			created := ImmichAlbum{
				ID:        fmt.Sprintf("alb-alice-%d", nextAlbumNum),
				AlbumName: body.AlbumName,
			}
			albums = append(albums, created)
			createdAlbums = append(createdAlbums, body.AlbumName)
			mu.Unlock()
			albumCreatedAt.Store(true)
			_ = json.NewEncoder(w).Encode(created)
		case r.Method == http.MethodPost && r.URL.Path == "/api/search/metadata":
			if firstSearch.CompareAndSwap(false, true) {
				searchSawAlbum.Store(albumCreatedAt.Load())
			}
			var body struct {
				OriginalFileName string `json:"originalFileName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"assets": map[string]any{
					"items": []map[string]string{
						{
							"id":               "asset-" + body.OriginalFileName,
							"originalFileName": body.OriginalFileName,
							"originalPath":     "/mnt/r2/galleries/personal/Alice/" + body.OriginalFileName,
						},
					},
				},
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/albums/") && strings.HasSuffix(r.URL.Path, "/assets"):
			cur := inFlightAdd.Add(1)
			for {
				prev := maxInFlightAdd.Load()
				if cur <= prev || maxInFlightAdd.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlightAdd.Add(-1)
			time.Sleep(15 * time.Millisecond)

			albumID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/albums/"), "/assets")
			var body struct {
				IDs []string `json:"ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			if addedByAlbumID[albumID] == nil {
				addedByAlbumID[albumID] = make(map[string]struct{})
			}
			for _, id := range body.IDs {
				addedByAlbumID[albumID][id] = struct{}{}
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	im := NewImmichClient(ImmichConfig{
		BaseURL:   ts.URL,
		APIKey:    "secret",
		LibraryID: "lib-1",
	})
	w := NewWorker(st, &fakeRclone{}, im, logger, 0)
	w.SetR2Prefix("galleries/personal/")
	w.SetAlbumSyncDelays([]time.Duration{0, 20 * time.Millisecond})

	// Simulate 200 photos uploaded in two overlapping batches of 100 into a new "Alice" folder
	// (with batch2 overlapping batch1 keys, just as Worker.runOnce/mergePaths does).
	batch1 := make([]string, 100)
	batch2 := make([]string, 200)
	for i := range 100 {
		batch1[i] = fmt.Sprintf("galleries/personal/Alice/batch1-%03d.jpg", i)
		batch2[i] = batch1[i]
		batch2[100+i] = fmt.Sprintf("galleries/personal/Alice/batch2-%03d.jpg", i)
	}

	var scheduleWG sync.WaitGroup
	scheduleWG.Add(2)
	go func() {
		defer scheduleWG.Done()
		w.scheduleAlbumSync(ctx, batch1)
	}()
	go func() {
		defer scheduleWG.Done()
		w.scheduleAlbumSync(ctx, batch2)
	}()
	scheduleWG.Wait()
	w.albumWG.Wait()

	if !searchSawAlbum.Load() {
		t.Fatalf("expected Alice album to be created upfront before first asset search")
	}
	if maxInFlightAdd.Load() > 1 {
		t.Fatalf("expected serialized AddAssetsToAlbum calls, got max concurrency %d", maxInFlightAdd.Load())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(createdAlbums) != 1 || createdAlbums[0] != "Alice" {
		t.Fatalf("expected exactly 1 Alice album created, got %v", createdAlbums)
	}
	if len(addedByAlbumID["alb-alice-1"]) != 200 {
		t.Fatalf("expected all 200 unique assets in alb-alice-1, got %d (albums: %v)", len(addedByAlbumID["alb-alice-1"]), albums)
	}
}

func TestAlbumSyncPartialAddResponseRetriesAndPreservesAll(t *testing.T) {
	var (
		mu             sync.Mutex
		albums         = []ImmichAlbum{{ID: "alb-alice", AlbumName: "Alice"}}
		albumAssets    = make(map[string]bool)
		failOnce       = true
		addCallCounter int
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/albums":
			_ = json.NewEncoder(w).Encode(albums)
		case r.Method == http.MethodPost && r.URL.Path == "/api/search/metadata":
			var body struct {
				OriginalFileName string `json:"originalFileName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"assets": map[string]any{
					"items": []map[string]string{
						{
							"id":               "id-" + body.OriginalFileName,
							"originalFileName": body.OriginalFileName,
							"originalPath":     "/mnt/r2/galleries/personal/Alice/" + body.OriginalFileName,
						},
					},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/albums/alb-alice/assets":
			var body struct {
				IDs []string `json:"ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			addCallCounter++
			type res struct {
				ID      string `json:"id"`
				Success bool   `json:"success"`
				Error   string `json:"error,omitempty"`
			}
			resp := make([]res, 0, len(body.IDs))
			for _, id := range body.IDs {
				if failOnce && id == "id-p2.jpg" {
					failOnce = false
					resp = append(resp, res{ID: id, Success: false, Error: "not_found"})
					continue
				}
				if albumAssets[id] {
					resp = append(resp, res{ID: id, Success: false, Error: "duplicate"})
					continue
				}
				albumAssets[id] = true
				resp = append(resp, res{ID: id, Success: true})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(resp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	im := NewImmichClient(ImmichConfig{
		BaseURL:   ts.URL,
		APIKey:    "secret",
		LibraryID: "lib-1",
	})
	w := NewWorker(st, &fakeRclone{}, im, logger, 0)
	w.SetR2Prefix("galleries/personal/")
	w.SetAlbumSyncDelays([]time.Duration{0, 10 * time.Millisecond})

	w.scheduleAlbumSync(ctx, []string{
		"galleries/personal/Alice/p1.jpg",
		"galleries/personal/Alice/p2.jpg",
	})
	w.albumWG.Wait()

	mu.Lock()
	defer mu.Unlock()
	if addCallCounter < 2 {
		t.Fatalf("expected retry after partial failure response, got %d call(s)", addCallCounter)
	}
	if !albumAssets["id-p1.jpg"] || !albumAssets["id-p2.jpg"] {
		t.Fatalf("expected both assets in album, got %v", albumAssets)
	}
}

func TestAlbumSyncEvictsDeletedCachedAlbum(t *testing.T) {
	var (
		mu             sync.Mutex
		albums         []ImmichAlbum
		nextAlbumNum   int
		failFirstAdd   = true
		addedByAlbumID = make(map[string][]string)
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/albums":
			mu.Lock()
			snapshot := append([]ImmichAlbum(nil), albums...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(snapshot)
		case r.Method == http.MethodPost && r.URL.Path == "/api/albums":
			var body struct {
				AlbumName string `json:"albumName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			nextAlbumNum++
			created := ImmichAlbum{
				ID:        fmt.Sprintf("alb-alice-%d", nextAlbumNum),
				AlbumName: body.AlbumName,
			}
			albums = append(albums, created)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(created)
		case r.Method == http.MethodPost && r.URL.Path == "/api/search/metadata":
			var body struct {
				OriginalFileName string `json:"originalFileName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"assets": map[string]any{
					"items": []map[string]string{
						{
							"id":               "asset-" + body.OriginalFileName,
							"originalFileName": body.OriginalFileName,
							"originalPath":     "/mnt/r2/galleries/personal/Alice/" + body.OriginalFileName,
						},
					},
				},
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/albums/") && strings.HasSuffix(r.URL.Path, "/assets"):
			albumID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/albums/"), "/assets")
			mu.Lock()
			shouldFail := failFirstAdd && albumID == "alb-alice-1"
			if shouldFail {
				failFirstAdd = false
				albums = nil // simulate user deleting the album in Immich
			}
			mu.Unlock()
			if shouldFail {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var body struct {
				IDs []string `json:"ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			addedByAlbumID[albumID] = append(addedByAlbumID[albumID], body.IDs...)
			mu.Unlock()
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	im := NewImmichClient(ImmichConfig{
		BaseURL:   ts.URL,
		APIKey:    "secret",
		LibraryID: "lib-1",
	})
	w := NewWorker(st, &fakeRclone{}, im, logger, 0)
	w.SetR2Prefix("galleries/personal/")
	w.SetAlbumSyncDelays([]time.Duration{0, 10 * time.Millisecond})

	w.scheduleAlbumSync(ctx, []string{"galleries/personal/Alice/photo1.jpg"})
	w.albumWG.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(addedByAlbumID["alb-alice-2"]) != 1 {
		t.Fatalf("expected asset added to recreated alb-alice-2, got %v", addedByAlbumID)
	}
}

func TestAlbumSyncWaitsWhileLibraryScanRunning(t *testing.T) {
	var (
		mu          sync.Mutex
		jobsChecks  int
		addedAssets []string
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs":
			mu.Lock()
			jobsChecks++
			active := 1
			if jobsChecks >= 3 {
				active = 0
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"library": map[string]any{
					"jobCounts": map[string]int{"active": active, "waiting": 0, "delayed": 0},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/albums":
			_ = json.NewEncoder(w).Encode([]ImmichAlbum{{ID: "alb-alice", AlbumName: "Alice"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/search/metadata":
			mu.Lock()
			scanDone := jobsChecks >= 3
			mu.Unlock()
			if !scanDone {
				_, _ = w.Write([]byte(`{"assets":{"items":[]}}`))
				return
			}
			var body struct {
				OriginalFileName string `json:"originalFileName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"assets": map[string]any{
					"items": []map[string]string{
						{
							"id":               "id-" + body.OriginalFileName,
							"originalFileName": body.OriginalFileName,
							"originalPath":     "/mnt/r2/galleries/personal/Alice/" + body.OriginalFileName,
						},
					},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/albums/alb-alice/assets":
			var body struct {
				IDs []string `json:"ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			addedAssets = append(addedAssets, body.IDs...)
			mu.Unlock()
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	im := NewImmichClient(ImmichConfig{
		BaseURL:   ts.URL,
		APIKey:    "secret",
		LibraryID: "lib-1",
	})
	w := NewWorker(st, &fakeRclone{}, im, logger, 0)
	w.SetR2Prefix("galleries/personal/")
	// Deliberately tiny post-scan delays so the test fails if retries are burned
	// while the library scan is still active.
	w.SetAlbumSyncDelays([]time.Duration{0, 10 * time.Millisecond})
	w.albumScanPollInterval = 15 * time.Millisecond

	w.scheduleAlbumSync(ctx, []string{"galleries/personal/Alice/slow-scan.jpg"})
	w.albumWG.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(addedAssets) != 1 || addedAssets[0] != "id-slow-scan.jpg" {
		t.Fatalf("expected asset added after active scan completed, got %v (jobsChecks=%d)", addedAssets, jobsChecks)
	}
}

func TestRcloneRefreshTargetedDirsAndRecovery(t *testing.T) {
	t.Run("multiple targeted dirs use dir and dir2 without recursive", func(t *testing.T) {
		var bodies []map[string]any
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/vfs/refresh" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			bodies = append(bodies, body)
			_, _ = w.Write([]byte(`{"result":{"Trips/Goa":"OK","personal/2026/12":"OK"}}`))
		}))
		defer ts.Close()

		client := NewRcloneClient(RcloneConfig{
			BaseURL:  ts.URL,
			VFSName:  "r2:galleries",
			R2Prefix: "galleries/",
		})
		keys := []string{
			"galleries/personal/2026/12/a.jpg",
			"galleries/personal/2026/12/b.jpg",
			"galleries/Trips/Goa/c.jpg",
		}
		if err := client.Refresh(context.Background(), keys); err != nil {
			t.Fatalf("Refresh failed: %v", err)
		}
		if len(bodies) != 1 {
			t.Fatalf("expected 1 vfs/refresh call, got %d: %v", len(bodies), bodies)
		}
		got := bodies[0]
		if got["fs"] != "r2:galleries" || got["dir"] != "Trips/Goa" || got["dir2"] != "personal/2026/12" {
			t.Fatalf("unexpected vfs/refresh payload: %v", got)
		}
		if _, hasDir1 := got["dir1"]; hasDir1 {
			t.Fatalf("must not emit dir1 key: %v", got)
		}
		if _, hasRecursive := got["recursive"]; hasRecursive {
			t.Fatalf("expected recursive omitted for targeted dirs, got %v", got)
		}
	})

	t.Run("empty objectKeys performs full recursive refresh", func(t *testing.T) {
		var body map[string]any
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, _ = w.Write([]byte(`{"result":{"":"OK"}}`))
		}))
		defer ts.Close()

		client := NewRcloneClient(RcloneConfig{
			BaseURL:  ts.URL,
			VFSName:  "r2:galleries",
			R2Prefix: "galleries/",
		})
		if err := client.Refresh(context.Background(), nil); err != nil {
			t.Fatalf("Refresh(nil) failed: %v", err)
		}
		if body["fs"] != "r2:galleries" || body["recursive"] != "true" {
			t.Fatalf("unexpected full vfs/refresh payload: %v", body)
		}
		if _, hasDir := body["dir"]; hasDir {
			t.Fatalf("expected no dir key on full refresh, got %v", body)
		}
	})

	t.Run("missing new sibling dirs recover via shared cached ancestor non-recursively", func(t *testing.T) {
		cached := map[string]bool{
			"":         true,
			"personal": true,
		}
		var calls []map[string]any
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			calls = append(calls, body)

			if _, hasRec := body["recursive"]; hasRec {
				t.Errorf("ancestor recovery must not use recursive=true: %v", body)
			}

			result := make(map[string]string)
			for k, v := range body {
				if !strings.HasPrefix(k, "dir") {
					continue
				}
				d, _ := v.(string)
				if !cached[d] {
					result[d] = "file does not exist"
					continue
				}
				result[d] = "OK"
				switch d {
				case "personal":
					cached["personal/2027"] = true
				case "personal/2027":
					cached["personal/2027/01"] = true
					cached["personal/2027/02"] = true
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
		}))
		defer ts.Close()

		client := NewRcloneClient(RcloneConfig{
			BaseURL:  ts.URL,
			VFSName:  "r2:galleries",
			R2Prefix: "galleries/",
		})
		keys := []string{
			"galleries/personal/2027/01/a.jpg",
			"galleries/personal/2027/02/b.jpg",
		}
		if err := client.Refresh(context.Background(), keys); err != nil {
			t.Fatalf("Refresh failed: %v", err)
		}

		// Verify personal was refreshed only once across both sibling dirs.
		var personalCount int
		for _, c := range calls {
			if c["dir"] == "personal" && len(c) == 2 {
				personalCount++
			}
		}
		if personalCount != 1 {
			t.Fatalf("expected shared ancestor personal refreshed once, got %d calls: %v", personalCount, calls)
		}
	})

	t.Run("deleted empty prefix succeeds after refreshing parent", func(t *testing.T) {
		cached := map[string]bool{
			"":      true,
			"Trips": true,
		}
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			d, _ := body["dir"].(string)
			status := "file does not exist"
			if cached[d] {
				status = "OK"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]string{d: status},
			})
		}))
		defer ts.Close()

		client := NewRcloneClient(RcloneConfig{
			BaseURL:  ts.URL,
			VFSName:  "r2:galleries",
			R2Prefix: "galleries/",
		})
		if err := client.Refresh(context.Background(), []string{"galleries/Trips/Goa/last.jpg"}); err != nil {
			t.Fatalf("expected nil error for deleted empty prefix, got %v", err)
		}
	})

	t.Run("non-not-found refresh error fails fast", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"result":{"personal/2026/12":"permission denied"}}`))
		}))
		defer ts.Close()

		client := NewRcloneClient(RcloneConfig{
			BaseURL:  ts.URL,
			VFSName:  "r2:galleries",
			R2Prefix: "galleries/",
		})
		err := client.Refresh(context.Background(), []string{"galleries/personal/2026/12/a.jpg"})
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("expected permission denied error, got %v", err)
		}
	})
}

func TestWorkerUsesTargetedRefreshAndFallsBackToForget(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rc := &fakeRclone{}
	im := &fakeImmich{}

	w := NewWorker(st, rc, im, logger, 0)
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer stopCancel()
		w.Stop(stopCtx)
	}()

	// Happy path: Refresh called, Forget NOT called.
	if err := w.RequestSync(ctx, "upload", []string{"galleries/personal/2026/12/a.jpg"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		return im.scanCalls.Load() == 1 && !w.Status().Pending
	})
	if rc.refreshCalls.Load() != 1 || rc.forgetCalls.Load() != 0 {
		t.Fatalf("expected 1 refresh and 0 forget calls, got refresh=%d forget=%d", rc.refreshCalls.Load(), rc.forgetCalls.Load())
	}

	// Fallback path: Refresh fails -> Forget called and scan still proceeds.
	rc.mu.Lock()
	rc.refreshErr = errors.New("refresh failed")
	rc.mu.Unlock()
	if err := w.RequestSync(ctx, "upload", []string{"galleries/personal/2026/12/b.jpg"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		return im.scanCalls.Load() == 2 && !w.Status().Pending
	})
	if rc.forgetCalls.Load() != 1 {
		t.Fatalf("expected fallback forget call when refresh fails, got %d", rc.forgetCalls.Load())
	}

	// Both Refresh and Forget fail -> sync fails and schedules retry (no Immich scan).
	rc.mu.Lock()
	rc.forgetErr = errors.New("forget failed")
	rc.mu.Unlock()
	if err := w.RequestSync(ctx, "upload", []string{"galleries/personal/2026/12/c.jpg"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		return w.Status().ConsecutiveFailures >= 1
	})
	if im.scanCalls.Load() != 2 {
		t.Fatalf("expected no immich scan when both refresh and forget fail, got %d", im.scanCalls.Load())
	}

	// Manual full refresh (empty paths) failure must NOT call full vfs/forget (preserves warm VFS cache) and still triggers scan.
	rc.mu.Lock()
	rc.forgetErr = nil
	forgetBefore := rc.forgetCalls.Load()
	rc.mu.Unlock()
	if err := w.executeSync(ctx, "manual", nil); err != nil {
		t.Fatalf("expected manual full refresh failure to preserve cache and proceed to scan, got %v", err)
	}
	if im.scanCalls.Load() != 3 {
		t.Fatalf("expected scan to run on manual sync even when full refresh failed, got %d", im.scanCalls.Load())
	}
	if rc.forgetCalls.Load() != forgetBefore {
		t.Fatalf("manual full refresh failure must not wipe entire cache with vfs/forget (before=%d after=%d)", forgetBefore, rc.forgetCalls.Load())
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v", timeout)
}

func TestImmichAssetInspectionAndThumbChecks(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/search/metadata":
			_, _ = w.Write([]byte(`{"assets":{"items":[{"id":"a1","originalFileName":"IMG_001.jpg","originalPath":"/external/photos/2026/12/IMG_001.jpg","isOffline":false,"isTrashed":false,"hasMetadata":true,"thumbhash":"abc"}]}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/assets/a1":
			_, _ = w.Write([]byte(`{"id":"a1","originalFileName":"IMG_001.jpg","originalPath":"/external/photos/2026/12/IMG_001.jpg","isOffline":false,"isTrashed":false,"hasMetadata":true,"thumbhash":"abc"}`))
		case r.Method == http.MethodHead && r.URL.Path == "/api/assets/a1/thumbnail":
			if r.URL.Query().Get("size") == "preview" {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/assets/a1/thumbnail":
			if r.URL.Query().Get("size") == "preview" {
				_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodHead && r.URL.Path == "/api/assets/a2/thumbnail":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodHead && r.URL.Path == "/api/assets/a3/thumbnail":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	c := NewImmichClient(ImmichConfig{BaseURL: ts.URL, APIKey: "key", LibraryID: "lib"})
	ctx := context.Background()

	asset, err := c.FindAssetByObjectKey(ctx, "2026/12/IMG_001.jpg", "/external/photos")
	if err != nil || asset == nil || asset.ID != "a1" || !asset.HasMetadata || asset.Thumbhash != "abc" {
		t.Fatalf("unexpected FindAssetByObjectKey result: %+v, %v", asset, err)
	}
	if ok, sup, err := c.CheckThumbnailAvailable(ctx, "a1", "thumbnail"); err != nil || !sup || !ok {
		t.Fatalf("expected thumbnail available, got ok=%v sup=%v err=%v", ok, sup, err)
	}
	// 405 HEAD must gracefully fall back to bounded GET.
	if ok, sup, err := c.CheckThumbnailAvailable(ctx, "a1", "preview"); err != nil || !sup || !ok {
		t.Fatalf("expected preview GET fallback available, got ok=%v sup=%v err=%v", ok, sup, err)
	}
	if ok, sup, err := c.CheckThumbnailAvailable(ctx, "a2", "thumbnail"); err != nil || !sup || ok {
		t.Fatalf("expected thumbnail missing (404), got ok=%v sup=%v err=%v", ok, sup, err)
	}
	if ok, sup, err := c.CheckThumbnailAvailable(ctx, "a3", "thumbnail"); err != nil || sup || ok {
		t.Fatalf("expected unsupported (403), got ok=%v sup=%v err=%v", ok, sup, err)
	}
}

func TestCheckMergerFSHealth(t *testing.T) {
	rcloneDir := t.TempDir()
	unionDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(rcloneDir, "photo.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	mi := writeFakeMountInfo(t, unionDir, "fuse.mergerfs", "immich-union")

	client := NewRcloneClient(RcloneConfig{
		BaseURL:       "http://127.0.0.1:5572",
		MountPath:     rcloneDir,
		MergerFSPath:  unionDir,
		MountInfoPath: mi,
	})
	// Unexpectedly empty mergerfs while rclone non-empty -> must fail health check!
	if err := client.CheckMergerFSHealth(context.Background()); err == nil || !strings.Contains(err.Error(), "unexpectedly empty") {
		t.Fatalf("expected unexpectedly empty mergerfs error, got %v", err)
	}

	// Populate union dir -> health check passes!
	if err := os.WriteFile(filepath.Join(unionDir, "photo.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := client.CheckMergerFSHealth(context.Background()); err != nil {
		t.Fatalf("expected healthy mergerfs, got %v", err)
	}
	if fi, err := client.ConfirmObjectReadable(context.Background(), unionDir, "photo.jpg", 1); err != nil || fi.Size() != 1 {
		t.Fatalf("ConfirmObjectReadable failed: %v, %v", fi, err)
	}
}

func TestImmichIsLibraryScanRunningModernAndLegacy(t *testing.T) {
	ctx := context.Background()

	// Modern GET /api/queues endpoint returns active/waiting counts.
	modern := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/queues":
			_, _ = w.Write([]byte(`[
				{"name":"thumbnailGeneration","statistics":{"active":2,"waiting":10}},
				{"name":"library","statistics":{"active":1,"waiting":0}}
			]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer modern.Close()
	cModern := NewImmichClient(ImmichConfig{BaseURL: modern.URL, APIKey: "k", LibraryID: "lib-1"})
	running, supported, err := cModern.IsLibraryScanRunning(ctx)
	if err != nil || !supported || !running {
		t.Fatalf("expected modern queue running=true supported=true err=nil, got running=%v supported=%v err=%v", running, supported, err)
	}

	// Fallback to legacy GET /api/jobs when /api/queues returns 404.
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/queues":
			w.WriteHeader(http.StatusNotFound)
		case "/api/jobs":
			_, _ = w.Write([]byte(`{"library":{"jobCounts":{"active":0,"waiting":2,"delayed":0}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer legacy.Close()
	cLegacy := NewImmichClient(ImmichConfig{BaseURL: legacy.URL, APIKey: "k", LibraryID: "lib-1"})
	running, supported, err = cLegacy.IsLibraryScanRunning(ctx)
	if err != nil || !supported || !running {
		t.Fatalf("expected legacy jobs fallback running=true supported=true err=nil, got running=%v supported=%v err=%v", running, supported, err)
	}
}

func TestWorkerEnforcesMinCooldownAndMaxWait(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC)
	w := NewWorker(st, &fakeRclone{}, &fakeImmich{}, logger, 5*time.Second)
	w.SetClock(func() time.Time { return now })
	w.SetScanCoalesceBounds(30*time.Second, 20*time.Second)

	// 1. First request schedules at now + debounce (5s).
	if err := w.RequestSync(ctx, "upload", []string{"a.jpg"}); err != nil {
		t.Fatal(err)
	}
	if got := *w.Status().NextAttemptAt; !got.Equal(now.Add(5 * time.Second)) {
		t.Fatalf("expected first nextAttemptAt=%v, got %v", now.Add(5*time.Second), got)
	}

	// 2. Repeated requests during a continuous burst cap at pendingSince + maxScanWait (20s).
	now = now.Add(18 * time.Second)
	if err := w.RequestSync(ctx, "upload", []string{"b.jpg"}); err != nil {
		t.Fatal(err)
	}
	wantMax := time.Date(2026, 12, 31, 22, 0, 20, 0, time.UTC)
	if got := *w.Status().NextAttemptAt; !got.Equal(wantMax) {
		t.Fatalf("expected max-wait capped nextAttemptAt=%v, got %v", wantMax, got)
	}

	// 3. After a completed scan, a debounced upload request respects minScanCooldown (30s) even with 5s debounce.
	w.mu.Lock()
	completedAt := now
	w.state.Pending = false
	w.pendingSince = time.Time{}
	w.state.LastScanCompletedAt = &completedAt
	w.state.NextAttemptAt = nil
	w.mu.Unlock()

	now = now.Add(2 * time.Second)
	if err := w.RequestSync(ctx, "upload", []string{"c.jpg"}); err != nil {
		t.Fatal(err)
	}
	wantCooldown := completedAt.Add(30 * time.Second)
	if got := *w.Status().NextAttemptAt; !got.Equal(wantCooldown) {
		t.Fatalf("expected cooldown nextAttemptAt=%v, got %v", wantCooldown, got)
	}

	// 4. Manual TriggerNow bypasses both debounce and cooldown.
	if err := w.TriggerNow(ctx, "manual"); err != nil {
		t.Fatal(err)
	}
	if got := *w.Status().NextAttemptAt; !got.Equal(now) {
		t.Fatalf("expected manual trigger nextAttemptAt=%v, got %v", now, got)
	}
}

func TestImmichClientPrefixStrippingPaginationAndChunking(t *testing.T) {
	ctx := context.Background()
	var (
		mu          sync.Mutex
		chunkSizes  []int
		addedAssets = make(map[string]bool)
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/search/metadata":
			var body struct {
				OriginalFileName string `json:"originalFileName"`
				Size             int    `json:"size"`
				Page             int    `json:"page"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Page == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"assets": map[string]any{
						"items": []map[string]any{
							{"id": "wrong-folder", "originalFileName": body.OriginalFileName, "originalPath": "/external/photos/Other/" + body.OriginalFileName},
							{"id": "trashed-id", "originalFileName": body.OriginalFileName, "originalPath": "/external/photos/Trips/Goa/" + body.OriginalFileName, "isTrashed": true},
						},
						"nextPage": "2",
					},
				})
				return
			}
			// Page 2 returns the real non-trashed asset WITHOUT R2_PREFIX in originalPath.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"assets": map[string]any{
					"items": []map[string]any{
						{"id": "real-asset", "originalFileName": body.OriginalFileName, "originalPath": "/external/photos/Trips/Goa/" + body.OriginalFileName, "isTrashed": false},
					},
					"nextPage": nil,
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/albums/alb-1/assets":
			var body struct {
				IDs []string `json:"ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			chunkSizes = append(chunkSizes, len(body.IDs))
			type res struct {
				ID      string `json:"id"`
				Success bool   `json:"success"`
				Error   string `json:"error,omitempty"`
			}
			resp := make([]res, 0, len(body.IDs))
			for _, id := range body.IDs {
				if id == "bad-id" {
					resp = append(resp, res{ID: id, Success: false, Error: "not_found"})
					continue
				}
				addedAssets[id] = true
				resp = append(resp, res{ID: id, Success: true})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(resp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	c := NewImmichClient(ImmichConfig{BaseURL: ts.URL, APIKey: "k", LibraryID: "lib-1"})
	c.SetR2Prefix("galleries/personal/")

	id, err := c.FindAssetIDByObjectKey(ctx, "galleries/personal/Trips/Goa/uuid-beach.jpg")
	if err != nil || id != "real-asset" {
		t.Fatalf("expected real-asset after prefix stripping and pagination, got id=%q err=%v", id, err)
	}

	// Send 250 IDs including 1 bad ID -> must chunk at 100 and preserve all 249 successes.
	ids := make([]string, 0, 250)
	for i := range 249 {
		ids = append(ids, fmt.Sprintf("a-%03d", i))
	}
	ids = append(ids, "bad-id")

	res, err := c.AddAssetsToAlbumDetailed(ctx, "alb-1", ids)
	if err != nil {
		t.Fatalf("unexpected AddAssetsToAlbumDetailed error: %v", err)
	}
	if len(chunkSizes) != 3 || chunkSizes[0] != 100 || chunkSizes[1] != 100 || chunkSizes[2] != 50 {
		t.Fatalf("expected chunk sizes [100 100 50], got %v", chunkSizes)
	}
	if len(res.Succeeded) != 249 || len(res.Failed) != 1 || res.Failed[0].ID != "bad-id" {
		t.Fatalf("unexpected detailed result: succeeded=%d failed=%+v", len(res.Succeeded), res.Failed)
	}
}

func TestWorkerDefersScanAndAlbumSyncWhileUploadsActiveAndPreservesOver500Keys(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var (
		mu            sync.Mutex
		uploadsActive atomic.Bool
		scanCalls     atomic.Int32
		addedAssetIDs = make(map[string]bool)
		searchCalls   atomic.Int32
	)
	uploadsActive.Store(true)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/libraries/lib-1/scan":
			scanCalls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/queues":
			_, _ = w.Write([]byte(`[{"name":"library","statistics":{"active":0,"waiting":0}}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/albums":
			_ = json.NewEncoder(w).Encode([]ImmichAlbum{{ID: "alb-big", AlbumName: "BigTrip"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/search/metadata":
			searchCalls.Add(1)
			var body struct {
				OriginalFileName string `json:"originalFileName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"assets": map[string]any{
					"items": []map[string]string{
						{
							"id":               "id-" + body.OriginalFileName,
							"originalFileName": body.OriginalFileName,
							"originalPath":     "/external/photos/BigTrip/" + body.OriginalFileName,
						},
					},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/albums/alb-big/assets":
			var body struct {
				IDs []string `json:"ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			type res struct {
				ID      string `json:"id"`
				Success bool   `json:"success"`
			}
			out := make([]res, 0, len(body.IDs))
			for _, id := range body.IDs {
				addedAssetIDs[id] = true
				out = append(out, res{ID: id, Success: true})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(out)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	im := NewImmichClient(ImmichConfig{BaseURL: ts.URL, APIKey: "k", LibraryID: "lib-1"})
	im.SetR2Prefix("photos/")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(st, &fakeRclone{}, im, logger, 80*time.Millisecond)
	w.SetR2Prefix("photos/")
	w.SetAlbumSyncDelays([]time.Duration{0, 10 * time.Millisecond})
	w.albumScanPollInterval = 15 * time.Millisecond
	w.SetUploadsActiveCheck(func(context.Context) (bool, error) {
		return uploadsActive.Load(), nil
	})
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer stopCancel()
		w.Stop(stopCtx)
	}()

	// Enqueue 650 photos (> old 500 cap!) plus a manual trigger and a delete before scan runs.
	keys := make([]string, 650)
	for i := range 650 {
		keys[i] = fmt.Sprintf("photos/BigTrip/img-%04d.jpg", i)
	}
	if err := w.RequestSync(ctx, "upload", keys); err != nil {
		t.Fatal(err)
	}
	// Delete 1 photo — it must be excluded from the album while the other 649 are kept.
	if err := w.RequestSync(ctx, "delete", []string{keys[649]}); err != nil {
		t.Fatal(err)
	}

	// Uploads stay hidden in temp storage until verified, so album sync does not block on uploadsActive
	// and preserves ALL 649 remaining photos while excluding the deleted key.
	waitFor(t, 5*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(addedAssetIDs) == 649
	})
	mu.Lock()
	defer mu.Unlock()
	if addedAssetIDs["id-img-0649.jpg"] {
		t.Fatalf("deleted photo must not be added to album")
	}
	if !uploadsActive.Load() {
		t.Fatalf("expected uploadsActive still true during test")
	}
}

func TestWorkerManualScanScansLocalStagingFoldersIntoAlbumsEvenWhenRcloneDown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	localDir := t.TempDir()
	mustWrite := func(rel string) {
		full := filepath.Join(localDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("jpeg"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("galleries/personal/Trips/Goa/beach.jpg")
	mustWrite("galleries/personal/Trips/Goa/sunset.jpg")
	mustWrite("galleries/personal/2026/12/date-only.jpg")

	var mu sync.Mutex
	albums := map[string]string{}
	added := map[string][]string{}
	var scanCalls atomic.Int32

	immichSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/queues":
			_, _ = w.Write([]byte(`[{"name":"library","statistics":{"active":0,"waiting":0,"delayed":0}}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/libraries/lib-1/scan":
			scanCalls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/albums":
			mu.Lock()
			out := make([]ImmichAlbum, 0, len(albums))
			for name, id := range albums {
				out = append(out, ImmichAlbum{ID: id, AlbumName: name})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && r.URL.Path == "/api/albums":
			var req struct {
				AlbumName string `json:"albumName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			id := "alb-" + req.AlbumName
			mu.Lock()
			albums[req.AlbumName] = id
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(ImmichAlbum{ID: id, AlbumName: req.AlbumName})
		case r.Method == http.MethodPost && r.URL.Path == "/api/search/metadata":
			var req struct {
				OriginalFileName string `json:"originalFileName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"assets": map[string]any{
					"items": []map[string]any{{
						"id":               "id-" + req.OriginalFileName,
						"originalFileName": req.OriginalFileName,
						"originalPath":     "/external/photos/Trips/Goa/" + req.OriginalFileName,
					}},
					"nextPage": nil,
				},
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/albums/"):
			albumID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/albums/"), "/assets")
			var req struct {
				IDs []string `json:"ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			added[albumID] = append(added[albumID], req.IDs...)
			mu.Unlock()
			results := make([]map[string]any, 0, len(req.IDs))
			for _, id := range req.IDs {
				results = append(results, map[string]any{"id": id, "success": true})
			}
			_ = json.NewEncoder(w).Encode(results)
		default:
			http.NotFound(w, r)
		}
	}))
	defer immichSrv.Close()

	im := NewImmichClient(ImmichConfig{
		BaseURL:   immichSrv.URL,
		APIKey:    "k",
		LibraryID: "lib-1",
		Timeout:   5 * time.Second,
	})
	im.SetR2Prefix("galleries/personal/")

	rc := &fakeRclone{availableErr: errors.New("rclone down")}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(st, rc, im, logger, 10*time.Millisecond)
	w.SetR2Prefix("galleries/personal/")
	w.SetLocalStagingPath(localDir)
	w.SetAlbumSyncDelays([]time.Duration{10 * time.Millisecond, 20 * time.Millisecond})
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer stopCancel()
		w.Stop(stopCtx)
	}()

	if err := w.TriggerNow(ctx, "manual"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return scanCalls.Load() == 1 && len(added["alb-Trips/Goa"]) == 2
	})
	mu.Lock()
	defer mu.Unlock()
	if _, exists := albums["2026/12"]; exists {
		t.Fatalf("expected YYYY/MM date folder to be skipped from album creation")
	}
}

func TestImmichClientGetQueueStatusesModernAndLegacyFallback(t *testing.T) {
	ctx := context.Background()

	// 1. Modern GET /api/queues
	modernSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"name":"library","statistics":{"active":1,"waiting":2,"delayed":0}},
			{"name":"thumbnailGeneration","statistics":{"active":3,"waiting":14,"delayed":1}}
		]`))
	}))
	defer modernSrv.Close()

	modern := NewImmichClient(ImmichConfig{BaseURL: modernSrv.URL, APIKey: "k", LibraryID: "lib"})
	snap, err := modern.GetQueueStatuses(ctx)
	if err != nil {
		t.Fatalf("GetQueueStatuses modern failed: %v", err)
	}
	if !snap.Supported || snap.Library.Active != 1 || snap.Library.Waiting != 2 || snap.ThumbnailGeneration.Active != 3 || snap.ThumbnailGeneration.Waiting != 14 {
		t.Fatalf("unexpected modern queue snapshot: %+v", snap)
	}

	// 2. Fallback to legacy GET /api/jobs when /api/queues returns 404
	legacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/queues" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"library":{"jobCounts":{"active":0,"waiting":5,"delayed":0}},
			"thumbnailGeneration":{"jobCounts":{"active":2,"waiting":9,"delayed":0}}
		}`))
	}))
	defer legacySrv.Close()

	legacy := NewImmichClient(ImmichConfig{BaseURL: legacySrv.URL, APIKey: "k", LibraryID: "lib"})
	lsnap, err := legacy.GetQueueStatuses(ctx)
	if err != nil {
		t.Fatalf("GetQueueStatuses legacy failed: %v", err)
	}
	if !lsnap.Supported || lsnap.Library.Waiting != 5 || lsnap.ThumbnailGeneration.Active != 2 || lsnap.ThumbnailGeneration.Waiting != 9 {
		t.Fatalf("unexpected legacy queue snapshot: %+v", lsnap)
	}
}
