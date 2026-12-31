//go:build linux

package sysstats

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCollectorReadsProcAndDetectsLeak(t *testing.T) {
	root := t.TempDir()
	meminfo := `MemTotal:       4000000 kB
MemAvailable:   2500000 kB
Cached:          500000 kB
SReclaimable:    100000 kB
SwapTotal:       200000 kB
SwapFree:        150000 kB
`
	if err := os.WriteFile(filepath.Join(root, "meminfo"), []byte(meminfo), 0o600); err != nil {
		t.Fatal(err)
	}
	writeProc := func(pid, comm, status string) {
		dir := filepath.Join(root, pid)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeProc("self", "photo-vault", "VmRSS:\t   20480 kB\nVmSwap:\t       0 kB\nThreads:\t8\n")
	writeProc("101", "mergerfs", "VmRSS:\t   40960 kB\nVmSwap:\t    1024 kB\nThreads:\t12\n")
	writeProc("202", "rclone", "VmRSS:\t   61440 kB\nVmSwap:\t       0 kB\nThreads:\t10\n")

	now := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	col := NewCollector()
	col.procRoot = root
	col.minSampleGap = time.Minute
	col.now = func() time.Time { return now }

	first := col.RecordAndSnapshot()
	if !first.Supported {
		t.Fatalf("expected Supported=true")
	}
	if first.System.TotalBytes != 4000000*1024 || first.System.UsedBytes != 1500000*1024 {
		t.Fatalf("unexpected system memory: %+v", first.System)
	}
	if !first.MergerFS.Found || first.MergerFS.RSSBytes != 40960*1024 || first.MergerFS.Threads != 12 {
		t.Fatalf("unexpected mergerfs stats: %+v", first.MergerFS)
	}
	if !first.Rclone.Found || first.Rclone.RSSBytes != 61440*1024 {
		t.Fatalf("unexpected rclone stats: %+v", first.Rclone)
	}
	if first.PhotoVault.RSSBytes != 20480*1024 || first.PhotoVault.Goroutines <= 0 {
		t.Fatalf("unexpected self stats: %+v", first.PhotoVault)
	}
	if first.LeakWarning != "" {
		t.Fatalf("unexpected leak warning on initial sample: %q", first.LeakWarning)
	}

	// Simulate mergerfs growing from 40 MiB to 90 MiB over 12 minutes -> must trigger leakWarning.
	now = now.Add(12 * time.Minute)
	writeProc("101", "mergerfs", "VmRSS:\t   92160 kB\nVmSwap:\t    1024 kB\nThreads:\t12\n")
	second := col.RecordAndSnapshot()
	if len(second.History) != 2 || second.WindowSeconds != 720 {
		t.Fatalf("unexpected history/window: len=%d win=%d", len(second.History), second.WindowSeconds)
	}
	if second.MergerFS.DeltaBytes != (92160-40960)*1024 {
		t.Fatalf("unexpected mergerfs delta: %d", second.MergerFS.DeltaBytes)
	}
	if second.LeakWarning == "" {
		t.Fatalf("expected leak warning after +50 MiB (+125%%) mergerfs RSS growth")
	}
}
