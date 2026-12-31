// Package sysstats collects lightweight, pure-Go host and process memory telemetry
// for detecting memory growth/leaks in mergerfs, rclone, and photo-vault.
package sysstats

import (
	"runtime"
	"sync"
	"time"
)

const (
	defaultHistoryCap    = 60
	defaultSampleMinGap  = 30 * time.Second
	leakMinSpan          = 10 * time.Minute
	leakMinAbsGrowthByte = 32 * 1024 * 1024 // 32 MiB
	leakMinRatio         = 1.5              // +50% growth
)

// SystemMemory holds host-level RAM and swap figures from /proc/meminfo.
type SystemMemory struct {
	TotalBytes     int64 `json:"totalBytes"`
	UsedBytes      int64 `json:"usedBytes"`
	AvailableBytes int64 `json:"availableBytes"`
	CachedBytes    int64 `json:"cachedBytes"`
	SwapTotalBytes int64 `json:"swapTotalBytes"`
	SwapUsedBytes  int64 `json:"swapUsedBytes"`
}

// ProcessMemory holds RSS/swap/thread metrics for an external mount daemon (mergerfs or rclone).
type ProcessMemory struct {
	Found        bool  `json:"found"`
	PID          int   `json:"pid,omitempty"`
	ProcessCount int   `json:"processCount,omitempty"`
	RSSBytes     int64 `json:"rssBytes"`
	SwapBytes    int64 `json:"swapBytes"`
	Threads      int   `json:"threads"`
	DeltaBytes   int64 `json:"deltaBytes"`
}

// SelfMemory holds photo-vault's own OS RSS and Go runtime heap stats.
type SelfMemory struct {
	PID              int   `json:"pid"`
	RSSBytes         int64 `json:"rssBytes"`
	SwapBytes        int64 `json:"swapBytes"`
	GoHeapAllocBytes int64 `json:"goHeapAllocBytes"`
	GoHeapInuseBytes int64 `json:"goHeapInuseBytes"`
	GoSysBytes       int64 `json:"goSysBytes"`
	Goroutines       int   `json:"goroutines"`
	DeltaBytes       int64 `json:"deltaBytes"`
}

// Sample is a single historical data point for lightweight leak sparklines.
type Sample struct {
	TS                 int64 `json:"ts"`
	MergerFSRSSBytes   int64 `json:"mergerfsRssBytes"`
	RcloneRSSBytes     int64 `json:"rcloneRssBytes"`
	PhotoVaultRSSBytes int64 `json:"photoVaultRssBytes"`
	SystemUsedBytes    int64 `json:"systemUsedBytes"`
}

// Snapshot is the JSON payload returned by GET /api/v1/storage/staging under "memory".
type Snapshot struct {
	Supported      bool          `json:"supported"`
	SampledAt      time.Time     `json:"sampledAt"`
	System         SystemMemory  `json:"system"`
	PhotoVault     SelfMemory    `json:"photoVault"`
	MergerFS       ProcessMemory `json:"mergerfs"`
	Rclone         ProcessMemory `json:"rclone"`
	History        []Sample      `json:"history,omitempty"`
	WindowSeconds  int64         `json:"windowSeconds,omitempty"`
	LeakWarning    string        `json:"leakWarning,omitempty"`
	UnavailableMsg string        `json:"unavailableMsg,omitempty"`
}

// Collector samples host/process memory into a bounded in-memory ring buffer.
type Collector struct {
	procRoot     string
	maxSamples   int
	minSampleGap time.Duration
	now          func() time.Time

	mu      sync.Mutex
	history []Sample
	lastAt  time.Time
}

// NewCollector creates a Collector reading from /proc (or a custom procRoot in tests).
func NewCollector() *Collector {
	return &Collector{
		procRoot:     "/proc",
		maxSamples:   defaultHistoryCap,
		minSampleGap: defaultSampleMinGap,
		now:          func() time.Time { return time.Now().UTC() },
	}
}

// RecordAndSnapshot takes a fresh reading, records it in the bounded ring buffer
// if at least minSampleGap has elapsed since the previous point, and returns the snapshot.
func (c *Collector) RecordAndSnapshot() Snapshot {
	return c.recordAndSnapshot(false)
}

// ForceRecordAndSnapshot takes a fresh reading and always appends it to the ring buffer
// (used after an explicit memory flush so the chart reflects the change immediately).
func (c *Collector) ForceRecordAndSnapshot() Snapshot {
	return c.recordAndSnapshot(true)
}

func (c *Collector) recordAndSnapshot(force bool) Snapshot {
	now := c.now()
	snap := readSnapshot(c.procRoot, now)

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	snap.PhotoVault.GoHeapAllocBytes = int64(ms.HeapAlloc)
	snap.PhotoVault.GoHeapInuseBytes = int64(ms.HeapInuse)
	snap.PhotoVault.GoSysBytes = int64(ms.Sys)
	snap.PhotoVault.Goroutines = runtime.NumGoroutine()

	if !snap.Supported {
		return snap
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	sample := Sample{
		TS:                 now.Unix(),
		MergerFSRSSBytes:   snap.MergerFS.RSSBytes,
		RcloneRSSBytes:     snap.Rclone.RSSBytes,
		PhotoVaultRSSBytes: snap.PhotoVault.RSSBytes,
		SystemUsedBytes:    snap.System.UsedBytes,
	}
	if force || len(c.history) == 0 || now.Sub(c.lastAt) >= c.minSampleGap {
		c.history = append(c.history, sample)
		if len(c.history) > c.maxSamples {
			excess := len(c.history) - c.maxSamples
			c.history = append([]Sample(nil), c.history[excess:]...)
		}
		c.lastAt = now
	}

	hist := make([]Sample, len(c.history))
	copy(hist, c.history)
	snap.History = hist

	if len(hist) >= 2 {
		oldest := hist[0]
		snap.WindowSeconds = sample.TS - oldest.TS
		if snap.WindowSeconds < 0 {
			snap.WindowSeconds = 0
		}
		snap.MergerFS.DeltaBytes = snap.MergerFS.RSSBytes - oldest.MergerFSRSSBytes
		snap.Rclone.DeltaBytes = snap.Rclone.RSSBytes - oldest.RcloneRSSBytes
		snap.PhotoVault.DeltaBytes = snap.PhotoVault.RSSBytes - oldest.PhotoVaultRSSBytes
		snap.LeakWarning = detectLeakWarning(oldest, sample, time.Duration(snap.WindowSeconds)*time.Second)
	}
	return snap
}

func detectLeakWarning(oldest, latest Sample, span time.Duration) string {
	if span < leakMinSpan {
		return ""
	}
	checks := []struct {
		name  string
		start int64
		end   int64
	}{
		{"mergerfs", oldest.MergerFSRSSBytes, latest.MergerFSRSSBytes},
		{"rclone", oldest.RcloneRSSBytes, latest.RcloneRSSBytes},
		{"photo-vault", oldest.PhotoVaultRSSBytes, latest.PhotoVaultRSSBytes},
	}
	for _, ch := range checks {
		if ch.start <= 0 {
			continue
		}
		diff := ch.end - ch.start
		if diff >= leakMinAbsGrowthByte && float64(ch.end) >= float64(ch.start)*leakMinRatio {
			return ch.name + " RSS grew significantly over the monitoring window"
		}
	}
	return ""
}
