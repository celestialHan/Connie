package team

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/daemon/team/internal/sessionlock"
	"connie/internal/daemon/team/internal/shared"
)

type degradedWorkerHost struct{ managed.Host }

func (degradedWorkerHost) Probe() runtime.Capabilities {
	return runtime.Capabilities{Backend: "app-server", State: "degraded", Resume: true}
}

func TestDegradedWorkerDefersDelivery(t *testing.T) {
	db := daemontest.Store(t)
	d := newService(Config{Store: db, Host: degradedWorkerHost{}})
	for _, kind := range []string{"message", "reply", "steer"} {
		w := model.Event{ID: kind, Kind: kind, TargetRole: "worker", Delivery: "queued"}
		if err := d.handle(t.Context(), Entry{Event: w}, Inbox{}, nil); err != runtime.ErrUnavailable {
			t.Fatalf("%s: got %v, want unavailable", kind, err)
		}
	}
	if rows, err := db.Rows(store.Outbox); err != nil || len(rows) != 0 {
		t.Fatal("unexpected terminal receipt", err)
	}
}

type spawnProbe struct {
	ManagedHost
	calls int
}

func (h *spawnProbe) Probe() runtime.Capabilities {
	h.calls++
	return runtime.Capabilities{}
}

func TestLaunchUsesMemberCreationOnly(t *testing.T) {
	host := &spawnProbe{}
	svc := service{host: host}
	// Neither role is installed. A spawn must enter launch validation directly.
	if err := svc.handle(t.Context(), Entry{Event: model.Event{Kind: "spawn"}}, Inbox{}, nil); err != nil || host.calls != 1 {
		t.Fatalf("spawn checks = %d, err = %v", host.calls, err)
	}
}

func TestProjectDispatchIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &inspectHost{}
		svc := newService(Config{Store: daemontest.Store(t), Client: &auth.Client{}, Host: host})
		defer svc.drain()
		blocked := make(chan struct{})
		calls := make(chan string, 2)
		host.inspect = func(space string) {
			if space == "slow" {
				<-blocked
			}
			calls <- space
		}
		claims := []model.Event{
			{Kind: "wake", Session: "session", Space: "slow", Claim: "first"},
			{Kind: "wake", Session: "session", Space: "fast", Claim: "second"},
		}
		events := Events{
			Started:  time.Now(),
			Snapshot: &ExecutionSnapshot{Epoch: "epoch", Claims: claims},
			Inbox:    Inbox{Retry: func() { t.Error("unexpected retry") }},
		}
		if err := svc.HandleInboxEvents(t.Context(), events); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(calls) != 1 || <-calls != "fast" {
			t.Error("one stalled project blocked another")
		}
		if lock := svc.sessions.Try(sessionlock.ProjectKey(""), time.Time{}); lock != nil {
			lock.ReleaseSession()
			t.Error("bootstrap raced recovery")
		}
		// A reconnect must not restart the probe or block unrelated inbox rows.
		events.Started = time.Now()
		svc.router = directRouter{}
		events.Projects = map[string][]Entry{
			"other": {{Event: model.Event{Space: "other", Kind: "message", ID: "m"}}},
		}
		deliveries := 0
		events.Inbox.Deliver = func(ctx context.Context, entry Entry, delivery Delivery) error {
			deliveries++
			return nil
		}
		if err := svc.HandleInboxEvents(t.Context(), events); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if deliveries != 1 {
			t.Errorf("unrelated project delivered %d times, want once", deliveries)
		}
		close(blocked)
		synctest.Wait()
		if len(calls) != 1 || <-calls != "slow" {
			t.Fatal("recovery did not drain")
		}
	})
}

func TestInboxSerializesOnlyTheTargetSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := daemontest.Store(t)
		if err := db.Transaction(func(tx *store.Tx) error {
			for _, id := range []string{"a", "b"} {
				member := model.Worker{ID: id, Space: "s", Session: "session-" + id}
				if err := tx.Save(store.Worker, id, member); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		p := newService(Config{Store: db})
		p.sessions.Open()
		defer p.sessions.Pause()

		batch := []Entry{
			{Event: model.Event{TargetRole: "worker", Kind: "task", TaskData: model.TaskData{Worker: "a"}, Delivery: "dispatching", ID: "busy"}},
			{Event: model.Event{Kind: "message", Worker: "a", Delivery: "dispatching", ID: "question"}},
			{Event: model.Event{TargetRole: "worker", Kind: "message", Worker: "b", Delivery: "dispatching", ID: "first"}},
			{Event: model.Event{TargetRole: "worker", Kind: "reply", Worker: "b", Delivery: "dispatching", ID: "second"}},
		}
		held := p.sessions.Acquire(t.Context(), sessionlock.SessionKey("s", "session-a"))
		defer held.ReleaseSession()
		calls := make(chan string, 4)
		retries := 0
		inbox := Inbox{Retry: func() { retries++ }, Unconfirmed: func(e model.Event) error { calls <- e.ID; return nil }}
		events := Events{Started: time.Now(), Projects: map[string][]Entry{"s": batch}, Inbox: inbox}
		if err := p.HandleInboxEvents(t.Context(), events); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(calls) != 3 || retries != 1 {
			t.Fatal("one busy session blocked unrelated inputs")
		}
		var ordered []string
		for range 3 {
			if id := <-calls; id != "question" {
				ordered = append(ordered, id)
			}
		}
		if len(ordered) != 2 || ordered[0] != "first" || ordered[1] != "second" {
			t.Fatal("wrong recipient or lost Worker order")
		}
		events.Started = time.Now()
		events.Snapshot = &ExecutionSnapshot{Epoch: "epoch", Claims: []model.Event{{Kind: "wake", Session: "session", Space: "s", Claim: "claim"}}}
		if err := p.HandleInboxEvents(t.Context(), events); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(calls) != 0 || retries != 2 {
			t.Fatal("recovery raced active session")
		}
	})
}

type inspectHost struct {
	managed.Host
	inspect func(space string)
}

func (h *inspectHost) Reconcile(ctx context.Context, spec model.Spec) (model.Evidence, error) {
	h.inspect(spec.Space)
	return model.Evidence{Spec: spec, Verified: true, Owned: true, State: "running"}, nil
}

type directRouter struct{}

func (directRouter) HandleInboxEvent(ctx context.Context, event model.Event) (Delivery, error) {
	return Delivery{Kind: Direct}, nil
}

func TestRecoveryHandsOffThroughDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &inspectHost{}
		svc := newService(Config{Store: daemontest.Store(t), Client: &auth.Client{}, Host: host})
		defer svc.drain()
		key := sessionlock.LogicalKey("s")
		checkHeld := func(stage string) {
			t.Helper()
			if lock := svc.sessions.Try(key, time.Time{}); lock != nil {
				lock.ReleaseSession()
				t.Errorf("admitted during %s", stage)
			}
		}
		recovered := false
		svc.router = directRouter{}
		host.inspect = func(space string) {
			checkHeld("recovery")
			recovered = true
		}
		batch := []Entry{{Event: model.Event{Space: "s", Kind: "message", ID: "original"}}}
		deliveries, retries := 0, 0
		inbox := Inbox{
			Retry: func() { retries++ },
			Deliver: func(ctx context.Context, e Entry, delivery Delivery) error {
				if !recovered || !delivery.Router || e.ID != "original" {
					t.Error("unexpected delivery")
				}
				checkHeld("delivery")
				deliveries++
				return nil
			},
		}
		started := time.Now()
		time.Sleep(time.Millisecond) // Snapshot read precedes the handoff.
		events := Events{Started: started, Projects: map[string][]Entry{"s": batch}, Inbox: inbox}
		events.Snapshot = &ExecutionSnapshot{Epoch: "epoch", Claims: []model.Event{{Kind: "wake", Session: "session", Space: "s", Claim: "claim"}}}
		if err := svc.HandleInboxEvents(t.Context(), events); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if deliveries != 1 || retries != 0 {
			t.Fatal("event lost during recovery")
		}
		events.Snapshot = nil
		if err := svc.HandleInboxEvents(t.Context(), events); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if deliveries != 1 || retries != 1 {
			t.Fatal("stale snapshot should trigger a rescan without redelivery")
		}
	})
}

func TestResolveWorkerForTaskControls(t *testing.T) {
	db := daemontest.Store(t)

	task := model.Execution{ID: "task", Space: "space", Worker: "member", Spec: model.Spec{Session: "original"}}
	if err := db.SaveExecution(store.Queue, task); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		event model.Event
		want  deliveryTarget
		err   error
	}{
		{"defer member discovery", model.Event{Kind: shared.CooperativeNotice}, deliveryTarget{Mode: reserveLater}, nil},
		{"launch", model.Event{Kind: "spawn", Spawn: "request"}, reserveTarget(sessionlock.SpawnKey("space", "request")), nil},
		{"steer original session", model.Event{Kind: "steer", Task: "task"}, reserveTarget(sessionlock.SessionKey("space", "original")), nil},
		{"cancel before claim", model.Event{Kind: "cancel", Task: "unknown"}, reserveTarget(sessionlock.ProjectKey("space")), nil},
		{"unknown steer", model.Event{Kind: "steer", Task: "unknown"}, deliveryTarget{}, nil},
		{"different member", model.Event{Kind: "cancel", Task: "task", Worker: "other"}, deliveryTarget{}, runtime.ErrBinding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveWorker(db, "space", tc.event)
			if got != tc.want || err != tc.err {
				t.Fatalf("got %+v, %v, want %+v, %v", got, err, tc.want, tc.err)
			}
		})
	}
	if _, err := resolveWorker(db, "other", model.Event{Kind: "cancel", Task: "task"}); err != runtime.ErrBinding {
		t.Fatalf("cross-project cancellation returned %v", err)
	}
}

func TestEventRecipient(t *testing.T) {
	for _, tc := range []struct {
		name  string
		event model.Event
		want  recipientKind
	}{
		{"project finished", model.Event{Kind: "project_finished"}, toRouter},
		{"user to Router", model.Event{Kind: "message", TargetRole: "router"}, toRouter},
		{"Worker to Router", model.Event{Kind: "message", Worker: "from", TargetRole: "router"}, toRouter},
		{"Router to Worker", model.Event{Kind: "message", Worker: "to", TargetRole: "worker"}, toWorker},
		{"Worker reply", model.Event{Kind: "reply", TargetRole: "worker"}, toWorker},
		{"Router reply", model.Event{Kind: "reply", TargetRole: "router"}, toRouter},
		{"question", model.Event{Kind: "question", Worker: "from"}, toRouter},
		{"worker ready", model.Event{Kind: "worker_ready", Worker: "created"}, toRouter},
		{"worker joined", model.Event{Kind: "worker_joined", Worker: "member"}, toRouter},
		{"worker removed", model.Event{Kind: "worker_removed", Worker: "member", Notification: true}, toRouter},
		{"notice", model.Event{Kind: "worker_message_notice", TargetRole: "router", Notification: true}, unhandled},
		{"result", model.Event{Kind: "result_available", Worker: "from"}, toRouter},
		{"wake", model.Event{Kind: "wake"}, toRouter},
		{"spawn", model.Event{Kind: "spawn"}, launch},
		{"task", model.Event{Kind: "task"}, toWorker},
		{"steer", model.Event{Kind: "steer"}, toWorker},
		{"cancel", model.Event{Kind: "cancel"}, toWorker},
		{"membership notice", model.Event{Kind: CooperativeNotice}, toWorker},
		{"unknown", model.Event{Kind: "unknown"}, unhandled},
		{"invalid target", model.Event{Kind: "message", TargetRole: "unknown"}, unhandled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := recipient(&tc.event); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}
