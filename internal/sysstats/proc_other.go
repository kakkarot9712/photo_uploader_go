//go:build !linux

package sysstats

import (
	"os"
	"time"
)

func readSnapshot(_ string, now time.Time) Snapshot {
	return Snapshot{
		Supported:      false,
		SampledAt:      now,
		PhotoVault:     SelfMemory{PID: os.Getpid()},
		UnavailableMsg: "process memory stats require Linux /proc",
	}
}
