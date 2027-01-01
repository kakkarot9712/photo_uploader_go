package gallery

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

type fakeWarmerRclone struct {
	checkCalls atomic.Int32
	warmCalls  atomic.Int32
	failFirst  int32
	warmErr    error
}

func (f *fakeWarmerRclone) CheckAvailable(context.Context) error {
	if f.checkCalls.Add(1) <= f.failFirst {
		return errors.New("rclone starting up")
	}
	return nil
}

func (f *fakeWarmerRclone) WarmCache(context.Context) error {
	f.warmCalls.Add(1)
	return f.warmErr
}

func TestCacheWarmerRetriesAndReachesReady(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	rc := &fakeWarmerRclone{failFirst: 2}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	warmer := NewCacheWarmer(rc, logger)
	warmer.retryDelays = []time.Duration{0, 5 * time.Millisecond, 5 * time.Millisecond}

	warmer.Start(ctx)
	warmer.Wait(ctx)

	st := warmer.Status()
	if st.State != "ready" {
		t.Fatalf("expected state=ready, got %+v", st)
	}
	if st.Attempts != 3 || st.LastWarmedAt == nil || st.LastError != "" {
		t.Fatalf("unexpected warmer status: %+v", st)
	}
	if rc.warmCalls.Load() != 1 {
		t.Fatalf("expected 1 WarmCache call after check succeeded, got %d", rc.warmCalls.Load())
	}
}
