package team

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
)

type recoveryOrderHost struct {
	managed.Host
	observed []string
}

func (h *recoveryOrderHost) Reconcile(ctx context.Context, spec model.Spec) (model.Evidence, error) {
	h.observed = append(h.observed, spec.Work)
	return model.Evidence{Spec: spec, State: "running", Verified: true, Owned: true}, nil
}

func TestRecoveryObservesWorkersBeforeRouter(t *testing.T) {
	host := &recoveryOrderHost{}
	db := daemontest.Store(t)
	client := &auth.Client{}
	d := newService(Config{Client: client, Store: db, Host: host})
	var claims []model.Event
	for _, item := range []model.Event{
		{Kind: "wake", ID: "router"},
		{Kind: "task", ID: "first", Task: "task-1"},
		{Kind: "spawn", ID: "launch", Spawn: "spawn-1"},
		{Kind: "task", ID: "last", Task: "task-2"},
	} {
		item.Space, item.Claim, item.Session, item.State = "space", "claim-"+item.ID, "session-"+item.ID, "running"
		claims = append(claims, item)
	}
	events := Events{
		Snapshot: &ExecutionSnapshot{Epoch: "epoch", Claims: claims},
		Inbox:    Inbox{Retry: func() { t.Error("unexpected retry") }},
	}
	if err := d.HandleInboxEvents(t.Context(), events); err != nil {
		t.Fatal(err)
	}
	d.drain()
	if len(host.observed) != len(claims) || host.observed[len(claims)-1] != "router" {
		t.Fatalf("expected Router recovery after all Workers, got %v", host.observed)
	}
}

func TestRecoveryChecksOnlyChangedOrLostClaims(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &recoveryOrderHost{}
		svc := newService(Config{Client: &auth.Client{}, Store: daemontest.Store(t), Host: host})
		defer svc.drain()
		var claims []model.Event
		for _, id := range []string{"a", "b"} {
			claims = append(claims, model.Event{Space: "s", Kind: "task", ID: id, Task: id, Session: id, Claim: id, State: "started"})
		}
		epoch := "first"
		submit := func(want ...string) {
			t.Helper()
			host.observed = nil
			events := Events{
				Started:  time.Now(),
				Snapshot: &ExecutionSnapshot{Epoch: epoch, Claims: claims},
				Inbox:    Inbox{Retry: func() { t.Error("unexpected retry") }},
			}
			if err := svc.HandleInboxEvents(t.Context(), events); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if !slices.Equal(host.observed, want) {
				t.Fatalf("observed %v, want %v", host.observed, want)
			}
		}
		if err := svc.HandleInboxEvents(t.Context(), Events{Started: time.Now()}); err != nil {
			t.Fatal(err)
		}
		submit("a", "b")
		time.Sleep(time.Hour)
		submit()
		svc.retries.Lost("s", "b")
		submit("b")
		claims[0].LastSeq++
		submit("a")
		submit()
		all := claims
		claims = all[:1]
		submit() // A missing claim must not re-probe the remaining Worker.
		claims = all
		submit("b")
		epoch = "second"
		submit("a", "b")
	})
}

func TestRecoveryRetriesOnlyUncertainClaimAndStopsOnShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wakes atomic.Int32
		svc := newService(Config{Resync: func() { wakes.Add(1) }})
		defer svc.drain()
		svc.retries.Backoff("s", "task")()
		time.Sleep(9 * time.Second)
		synctest.Wait()
		if wakes.Load() != 0 {
			t.Fatal("retry fired early")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if wakes.Load() != 1 {
			t.Fatal("missing retry")
		}
		previous := svc.retries.Snapshot()["s"]["task"]
		deferRetry := svc.retries.Backoff("s", "task")
		svc.retries.Lost("s", "task")
		deferRetry()
		svc.retries.Done("s", "task", previous)
		if !svc.retries.Snapshot()["s"]["task"].Ready() {
			t.Fatal("lost exit during observation")
		}
		svc.retries.Backoff("s", "task")()
		svc.drain()
		time.Sleep(time.Minute)
		synctest.Wait()
		if wakes.Load() != 2 || len(svc.retries.Snapshot()) != 0 {
			t.Fatal("previous generation retried")
		}
	})
}

func TestOnlyCompleteSnapshotCanRetireLocalRouter(t *testing.T) {
	for _, tc := range []struct {
		name           string
		startedLocally bool
		controller     string
		want           string
	}{
		{"saved before restart", false, "owner", "completed"},
		{"started and finished between snapshots", true, "owner", "completed"},
		{"controller changed", false, "other", "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := daemontest.Store(t)
				svc := newService(Config{Client: &auth.Client{Token: "owner"}, Store: db})
				defer svc.drain()
				events := Events{Inbox: Inbox{Retry: func() { t.Error("unexpected retry") }}}
				syncServer := func() {
					t.Helper()
					batch := events
					batch.Started = time.Now()
					batch.Snapshot = &ExecutionSnapshot{Epoch: "epoch"}
					if err := svc.HandleInboxEvents(t.Context(), batch); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				}
				if tc.startedLocally {
					syncServer()
					svc.retries.Mark("s", "wake")
				}
				r := model.Execution{ID: "s", Space: "s", State: "running", ControllerGrant: auth.Digest([]byte(tc.controller)),
					Spec: model.Spec{Claim: "wake", Work: "wake", Session: "session"}}
				if err := db.SaveExecution(store.Router, r); err != nil {
					t.Fatal(err)
				}
				check := func(want string) {
					t.Helper()
					got, found, err := db.GetExecution(store.Router, r.ID)
					if err != nil || !found || got.State != want {
						t.Fatalf("Router state %q, want %q, err %v", got.State, want, err)
					}
				}
				if err := svc.HandleInboxEvents(t.Context(), events); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				check("running")
				syncServer()
				check(tc.want)
			})
		})
	}
}

type projectHost struct {
	managed.Host
	retired []model.Spec
}

func (h *projectHost) RetireRouter(spec model.Spec) {
	h.retired = append(h.retired, spec)
}

func TestFinishRequiresCurrentClaimAndSession(t *testing.T) {
	host := &projectHost{}
	db := daemontest.Store(t)
	client := &auth.Client{ID: "daemon", Token: "grant"}
	l := newService(Config{Store: db, Host: host, Client: client})
	defer l.drain()
	current := model.Execution{
		ID: "space", Space: "space", State: "running", CredentialPending: true,
		ControllerGrant: auth.Digest([]byte(client.Token)),
		Spec:            model.Spec{Claim: "current-claim", Session: "current-session"},
	}
	if err := db.SaveExecution(store.Router, current); err != nil {
		t.Fatal(err)
	}
	finish := func(claim, session string) {
		t.Helper()
		event := model.Event{ID: "finish", Kind: "project_finished", Daemon: client.ID, Space: current.Space, Claim: claim, Session: session}
		if err := db.Transaction(func(tx *store.Tx) error { return tx.Save(store.Inbox, event.ID, event) }); err != nil {
			t.Fatal(err)
		}
		if err := l.consume(t.Context(), []Entry{{Event: event}}, Inbox{}); err != nil {
			t.Fatal(err)
		}
		if rows, err := db.Rows(store.Inbox); err != nil || len(rows) != 0 {
			t.Fatalf("finish remained in inbox: %d rows, %v", len(rows), err)
		}
	}
	finish("old-claim", current.Session)
	finish(current.Claim, "old-session")
	client.Token = "another-grant"
	finish(current.Claim, current.Session)
	client.Token = "grant"
	got, found, err := db.GetExecution(store.Router, current.Space)
	if err != nil || !found || got.State != "running" || !got.CredentialPending || len(host.retired) != 0 {
		t.Fatalf("stale finish affected current Router: state=%q retired=%d err=%v", got.State, len(host.retired), err)
	}
	finish(current.Claim, current.Session)
	got, found, err = db.GetExecution(store.Router, current.Space)
	if err != nil || !found || got.State != "completed" || got.CredentialPending {
		t.Fatalf("current Router did not finish: state=%q err=%v", got.State, err)
	}
	// A duplicate event must not retire the execution twice.
	finish(current.Claim, current.Session)
	if len(host.retired) != 1 || host.retired[0].Space != current.Space ||
		host.retired[0].Session != current.Session || host.retired[0].Claim != current.Claim {
		t.Fatal("expected only the matching Router session to retire")
	}
}

func TestRecoveryReconfirmsPendingRouterForNewServerEpoch(t *testing.T) {
	rt := managed.New(t.Context(), managed.Config{Mock: true})
	defer rt.Close()
	spec := model.Spec{Space: "space", Claim: "wake", Session: "session", Work: "work"}
	if _, err := rt.GetHost().StartRouter(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	db := daemontest.Store(t)
	r := newService(Config{Client: &auth.Client{}, Store: db, Host: rt.GetHost()})
	defer r.drain()
	binding := model.Execution{ID: spec.Space, Space: spec.Space, Spec: spec, State: "running",
		CredentialPending: true, ReconcileEpoch: "old", Seq: 1}
	if err := db.SaveExecution(store.Router, binding); err != nil {
		t.Fatal(err)
	}
	wake := model.Event{
		ID: spec.Work, Kind: "wake", State: "unknown", Space: spec.Space, Claim: spec.Claim, Session: spec.Session,
	}
	for range 2 {
		if err := r.confirmRouter(t.Context(), "new", wake); err != nil {
			t.Fatal(err)
		}
	}
	got, found, err := db.GetExecution(store.Router, spec.Space)
	if err != nil || !found || got.Seq != 2 || got.ReconcileEpoch != "new" || !got.CredentialPending {
		t.Fatalf("expected one current-epoch report, got %+v, %v", got, err)
	}
}
