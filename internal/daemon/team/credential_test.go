package team

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/sessionlock"
)

func TestInboxCredentialRejectsReplacedMembership(t *testing.T) {
	d := service{store: daemontest.Store(t)}
	previous := model.Worker{ID: "member", Session: "session", Space: "space", Epoch: 1, State: "attached"}
	current := memberRecord{Worker: previous, Epoch: 2, Mode: "cooperative", Hash: "new"}
	if err := d.store.Transaction(func(tx *store.Tx) error { return tx.Save(store.Sessions, "cooperative:"+current.Session, current) }); err != nil {
		t.Fatal(err)
	}
	for _, refresh := range []bool{false, true} {
		if token, err := d.inboxCredential(t.Context(), previous, refresh); err != runtime.ErrBinding || token != "" {
			t.Fatal("old notification accepted for new membership", err)
		}
	}
}

type waitingHost struct {
	Host
	entered chan struct{}
	resume  chan struct{}
	calls   atomic.Int32
}

func (h *waitingHost) Refresh(ctx context.Context, spec model.Spec, token string) error {
	return ctx.Err()
}

func (h *waitingHost) Reconcile(ctx context.Context, s model.Spec) (model.Evidence, error) {
	if h.calls.Add(1) == 1 {
		close(h.entered)
	}
	select {
	case <-ctx.Done():
		return model.Evidence{}, ctx.Err()
	case <-h.resume:
		return model.Evidence{Spec: s, State: "running", Verified: true, Owned: true}, nil
	}
}

func TestRefreshRunsOnceOutsideDispatchAndIsDrainedOnEpochChange(t *testing.T) {
	var jobs sync.WaitGroup
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	db := daemontest.Store(t)
	defer func() {
		cancel()
		jobs.Wait()
	}()
	host := &waitingHost{entered: make(chan struct{}), resume: make(chan struct{})}
	r := model.Execution{ID: "space", Space: "space", State: "running", Spec: model.Spec{Claim: "claim", Session: "session"}}
	if err := db.SaveExecution(store.Router, r); err != nil {
		t.Fatal(err)
	}
	client := &auth.Client{}
	client.HTTP = daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(auth.Credential{Token: "role", Expires: time.Now().Add(time.Hour).UnixMilli()})
	}))
	svc := newService(Config{Client: client, Store: db, Host: host})
	svc.sessions.Open()
	jobs.Go(func() { client.RunRenewals(ctx) })
	client.RegisterCredential(r, auth.Credential{})
	select {
	case <-host.entered:
	case <-ctx.Done():
		t.Fatal("refresh did not start")
	}
	if lock := svc.sessions.Try(sessionlock.SessionKey("space", "other"), time.Time{}); lock == nil {
		t.Fatal("refresh blocked another session in the same project")
	} else {
		lock.ReleaseSession()
	}
	if lock := svc.sessions.Try(sessionlock.LogicalKey("space"), time.Time{}); lock != nil {
		lock.ReleaseSession()
		t.Fatal("concurrent input admitted during Router refresh")
	}
	close(host.resume)
	svc.drain()
	client.InvalidateCredentials()
	if host.calls.Load() != 1 {
		t.Fatal("invalid epoch transition")
	}
	if lock := svc.sessions.Try(sessionlock.LogicalKey("space"), time.Time{}); lock != nil {
		lock.ReleaseSession()
		t.Fatal("admission reopened before complete snapshot")
	}
}

func TestCredentialRefreshIsIndependentAcrossWorkerSessions(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	db := daemontest.Store(t)
	var jobs sync.WaitGroup
	host := &waitingHost{entered: make(chan struct{}), resume: make(chan struct{})}
	client := &auth.Client{}
	svc := newService(Config{Client: client, Store: db, Host: host})
	svc.sessions.Open()
	defer func() { cancel(); jobs.Wait(); svc.drain() }()
	for _, id := range []string{"a", "b"} {
		row := model.Execution{Space: "space", ID: id, State: "running", Spec: model.Spec{Task: id, Claim: "claim-" + id, Session: "session-" + id}}
		if err := db.SaveExecution(store.Queue, row); err != nil {
			t.Fatal(err)
		}
		client.RegisterCredential(row, auth.Credential{})
	}
	hold := svc.sessions.Acquire(ctx, sessionlock.SessionKey("space", "session-a"))
	if hold == nil {
		t.Fatal("failed to reserve session")
	}
	defer hold.ReleaseSession()
	jobs.Go(func() { client.RunRenewals(ctx) })
	select {
	case <-host.entered:
	case <-ctx.Done():
		t.Fatal("a busy Worker prevented another Worker from renewing")
	}
	if lock := svc.sessions.Try(sessionlock.SessionKey("space", "session-b"), time.Time{}); lock != nil {
		lock.ReleaseSession()
		t.Fatal("renewal did not reserve the second session")
	}
	if lock := svc.sessions.Try(sessionlock.LogicalKey("space"), time.Time{}); lock == nil {
		t.Fatal("Router blocked by Worker renewals")
	} else {
		lock.ReleaseSession()
	}
}
