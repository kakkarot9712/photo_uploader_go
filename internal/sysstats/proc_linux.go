//go:build linux

package sysstats

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func readSnapshot(procRoot string, now time.Time) Snapshot {
	snap := Snapshot{
		Supported: true,
		SampledAt: now,
		PhotoVault: SelfMemory{
			PID: os.Getpid(),
		},
	}

	sys, err := readMemInfo(filepath.Join(procRoot, "meminfo"))
	if err != nil {
		snap.Supported = false
		snap.UnavailableMsg = "unable to read /proc/meminfo"
		return snap
	}
	snap.System = sys

	// Read self RSS/swap.
	if st, err := readProcStatus(filepath.Join(procRoot, "self", "status")); err == nil {
		snap.PhotoVault.RSSBytes = st.rssBytes
		snap.PhotoVault.SwapBytes = st.swapBytes
	}

	// Scan numeric PID directories once to aggregate mergerfs and rclone RSS/threads.
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return snap
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		dir := filepath.Join(procRoot, entry.Name())
		kind := classifyProc(dir)
		if kind == "" {
			continue
		}
		st, err := readProcStatus(filepath.Join(dir, "status"))
		if err != nil {
			continue
		}
		var target *ProcessMemory
		switch kind {
		case "mergerfs":
			target = &snap.MergerFS
		case "rclone":
			target = &snap.Rclone
		}
		if target == nil {
			continue
		}
		target.Found = true
		if target.PID == 0 {
			target.PID = pid
		}
		target.ProcessCount++
		target.RSSBytes += st.rssBytes
		target.SwapBytes += st.swapBytes
		target.Threads += st.threads
	}
	return snap
}

type procStatus struct {
	rssBytes  int64
	swapBytes int64
	threads   int
}

func classifyProc(procDir string) string {
	if commBytes, err := os.ReadFile(filepath.Join(procDir, "comm")); err == nil {
		comm := strings.ToLower(strings.TrimSpace(string(commBytes)))
		switch {
		case comm == "mergerfs" || strings.HasPrefix(comm, "mergerfs"):
			return "mergerfs"
		case comm == "rclone":
			return "rclone"
		}
	}
	if cmdBytes, err := os.ReadFile(filepath.Join(procDir, "cmdline")); err == nil && len(cmdBytes) > 0 {
		first := cmdBytes
		if idx := bytes.IndexByte(cmdBytes, 0); idx >= 0 {
			first = cmdBytes[:idx]
		}
		exe := strings.ToLower(filepath.Base(strings.TrimSpace(string(first))))
		switch {
		case exe == "mergerfs":
			return "mergerfs"
		case exe == "rclone":
			return "rclone"
		}
	}
	return ""
}

func readProcStatus(statusPath string) (procStatus, error) {
	f, err := os.Open(statusPath)
	if err != nil {
		return procStatus{}, err
	}
	defer f.Close()

	var out procStatus
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "VmRSS:"):
			out.rssBytes = parseProcKiB(strings.TrimPrefix(line, "VmRSS:"))
		case strings.HasPrefix(line, "VmSwap:"):
			out.swapBytes = parseProcKiB(strings.TrimPrefix(line, "VmSwap:"))
		case strings.HasPrefix(line, "Threads:"):
			fields := strings.Fields(strings.TrimPrefix(line, "Threads:"))
			if len(fields) > 0 {
				if n, err := strconv.Atoi(fields[0]); err == nil {
					out.threads = n
				}
			}
		}
	}
	return out, scanner.Err()
}

func readMemInfo(memInfoPath string) (SystemMemory, error) {
	f, err := os.Open(memInfoPath)
	if err != nil {
		return SystemMemory{}, err
	}
	defer f.Close()

	var total, avail, cached, reclaimable, swapTotal, swapFree int64
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "MemTotal:"):
			total = parseProcKiB(strings.TrimPrefix(line, "MemTotal:"))
		case strings.HasPrefix(line, "MemAvailable:"):
			avail = parseProcKiB(strings.TrimPrefix(line, "MemAvailable:"))
		case strings.HasPrefix(line, "Cached:"):
			cached = parseProcKiB(strings.TrimPrefix(line, "Cached:"))
		case strings.HasPrefix(line, "SReclaimable:"):
			reclaimable = parseProcKiB(strings.TrimPrefix(line, "SReclaimable:"))
		case strings.HasPrefix(line, "SwapTotal:"):
			swapTotal = parseProcKiB(strings.TrimPrefix(line, "SwapTotal:"))
		case strings.HasPrefix(line, "SwapFree:"):
			swapFree = parseProcKiB(strings.TrimPrefix(line, "SwapFree:"))
		}
	}
	if err := scanner.Err(); err != nil {
		return SystemMemory{}, err
	}
	used := total - avail
	if used < 0 {
		used = 0
	}
	swapUsed := swapTotal - swapFree
	if swapUsed < 0 {
		swapUsed = 0
	}
	return SystemMemory{
		TotalBytes:     total,
		UsedBytes:      used,
		AvailableBytes: avail,
		CachedBytes:    cached + reclaimable,
		SwapTotalBytes: swapTotal,
		SwapUsedBytes:  swapUsed,
	}, nil
}

func parseProcKiB(rest string) int64 {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return 0
	}
	val, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || val < 0 {
		return 0
	}
	return val * 1024
}
