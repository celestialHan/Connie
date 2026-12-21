package engine

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/runtime"
)

func TestDiscoveryCoalescesChangesAndRetriesFailedUpdates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		probe := func() runtime.Capabilities { return runtime.Capabilities{} }
		var calls atomic.Int32
		d := newDiscovery(probe, "mock", slog.Default(), func(ctx context.Context, id string, body map[string]any) error {
			if calls.Add(1) == 1 {
				return runtime.ErrUnavailable
			}
			return nil
		})
		d.changed()
		d.changed()
		go d.run(ctx, func(ctx context.Context, changed func()) {})
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatalf("expected one initial update, got %d", calls.Load())
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatalf("expected one retry, got %d total updates", calls.Load())
		}
	})
}
