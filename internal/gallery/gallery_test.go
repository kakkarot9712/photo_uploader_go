package gallery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"photo-vault/internal/store"
)

func TestRcloneClient(t *testing.T) {
	mountDir := t.TempDir()
	imgPath := filepath.Join(mountDir, "2026", "12")
	if err := os.MkdirAll(imgPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imgPath, "test.jpg"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	var forgetBody map[string]any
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
			_, _ = w.Write([]byte(`{"mountPoints":[{"MountPoint":"` + mountDir + `","Fs":"r2:bucket"}]}`))
		case "/vfs/forget":
			_ = json.NewDecoder(r.Body).Decode(&forgetBody)
			_, _ = w.Write([]byte(`{"forgotten":["2026/12"]}`))
		case "/vfs/refresh":
			_, _ = w.Write([]byte(`{"result":{"2026/12":"OK"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	client := NewRcloneClient(RcloneConfig{
		BaseURL:   ts.URL,
		Username:  "rcuser",
		Password:  "rcpass",
		MountPath: mountDir,
		R2Prefix:  "galleries/personal/",
	})

	ctx := context.Background()
	if err := client.CheckAvailable(ctx); err != nil {
		t.Fatalf("CheckAvailable failed: %v", err)
	}
	if err := client.Forget(ctx, []string{"galleries/personal/2026/12/test.jpg"}); err != nil {
		t.Fatalf("Forget failed: %v", err)
	}
	if forgetBody["dir"] != "2026/12" {
		t.Fatalf("expected dir=2026/12, got %v", forgetBody)
	}
	if err := client.ConfirmPathState(ctx, "galleries/personal/2026/12/test.jpg", true); err != nil {
		t.Fatalf("ConfirmPathState exists failed: %v", err)
	}
	if err := client.ConfirmPathState(ctx, "galleries/personal/2026/12/missing.jpg", false); err != nil {
		t.Fatalf("ConfirmPathState absent failed: %v", err)
	}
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
	forgetCalls  atomic.Int32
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
	return nil
}
func (f *fakeRclone) Refresh(context.Context, []string) error              { return nil }
func (f *fakeRclone) ConfirmPathState(context.Context, string, bool) error { return nil }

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

	// Retry on transient error.
	rc.setAvailableErr(errors.New("mount temporarily offline"))
	_ = w.TriggerNow(ctx, "manual")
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
