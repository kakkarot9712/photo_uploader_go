//go:build linux || darwin || freebsd

package staging

import (
	"os"
	"syscall"
)

func freeDiskBytes(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	avail := uint64(st.Bavail) * uint64(st.Bsize)
	if avail > uint64(^uint64(0)>>1) {
		return int64(^uint64(0) >> 1), nil
	}
	return int64(avail), nil
}

func sameFilesystem(a, b string) (bool, error) {
	fiA, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	fiB, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	stA, okA := fiA.Sys().(*syscall.Stat_t)
	stB, okB := fiB.Sys().(*syscall.Stat_t)
	if !okA || !okB {
		return true, nil
	}
	return stA.Dev == stB.Dev, nil
}
