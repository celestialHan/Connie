package execution

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestReportsWaitForAckAndRetryOnlyFailedSends(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newSettlementQueue()
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); synctest.Wait() }()
		var calls atomic.Int32
		settle := func(ctx context.Context, task, claim string) settlementState {
			switch calls.Add(1) {
			case 1:
				return awaitAck
			case 2:
				return retrySettlement
			default:
				return settledTask
			}
		}
		go q.run(ctx, settle)
		q.submit("task", "claim")
		synctest.Wait()
		q.submit("task", "claim")
		q.acknowledge("stale")
		time.Sleep(time.Minute)
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatalf("polled pending ACK %d times", calls.Load())
		}
		q.acknowledge("claim")
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatal("lost matching ACK")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		q.acknowledge("claim")
		synctest.Wait()
		if calls.Load() != 3 {
			t.Fatalf("wrong retry count: %d", calls.Load())
		}
	})
}

func TestAckRacingStopCommitIsNotLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newSettlementQueue()
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); synctest.Wait() }()
		var calls atomic.Int32
		settle := func(ctx context.Context, task, claim string) settlementState {
			if calls.Add(1) == 1 {
				q.acknowledge(claim)
				return awaitAck
			}
			return settledTask
		}
		go q.run(ctx, settle)
		q.submit("task", "claim")
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatal("lost ACK during stop event submission")
		}
	})
}

func TestReportsRetainCompletionRacingAnEmptyCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newSettlementQueue()
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); synctest.Wait() }()
		var calls atomic.Int32
		settle := func(ctx context.Context, task, claim string) settlementState {
			if calls.Add(1) == 1 {
				q.submit(task, claim)
				q.submit(task, claim)
			}
			return settledTask
		}
		go q.run(ctx, settle)
		q.submit("task", "claim")
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatalf("expected one follow-up for the persisted result, got %d calls", calls.Load())
		}
	})
}
