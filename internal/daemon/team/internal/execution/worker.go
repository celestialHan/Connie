// Package execution drives sessions started by the Daemon.
package execution

import (
	"context"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/daemon/team/internal/sessionlock"
	"connie/internal/daemon/team/internal/shared"
)

type object = map[string]any

// Executor owns sessions and runs their assigned tasks.
type Executor struct {
	shared.Resources
	sessions    *sessionlock.Locks
	Host        managed.Host
	retries     *shared.Retries
	recovery    workerRecovery
	resync      func()
	settlements *settlementQueue
}

func New(cfg shared.RoleConfig, sessions *sessionlock.Locks) *Executor {
	d := &Executor{
		Resources: shared.Resources{Client: cfg.Client, Store: cfg.Store}, sessions: sessions,
		retries: cfg.Retries, Host: cfg.Host, settlements: newSettlementQueue(), resync: cfg.Resync,
	}
	if cfg.Hooks != nil {
		d.bindHooks(cfg.Hooks)
	}
	return d
}

func (d *Executor) bindHooks(rt managed.WorkerHooks) {
	rt.ConfigureFacts(Facts{HostFacts: store.HostFacts{DB: d.Store}, Worker: d})
	rt.ConfigureWorkerApproval(d.RequestApproval)
	rt.ConfigureWorkerLoss(func(space, claim, task string) {
		// A lost terminal write can be retried locally even while the Server is offline.
		if task != "" {
			d.Completed(task, claim)
		}
		d.retries.Lost(space, claim)
	})
}

func (d *Executor) claim(ctx context.Context, w model.Event, id string, body object) (model.Event, error) {
	d.retries.Mark(w.Space, w.ID)
	return d.ClaimEvent(ctx, w, id, body)
}

func (d *Executor) liveWorker(w model.Worker) (model.Evidence, bool) {
	host, ok := d.Host.(managed.WorkerHost)
	if !ok || w.State != "attached" {
		return model.Evidence{}, false
	}
	proof, secret, err := host.WorkerGrant(w.Session)
	live := err == nil && secret != "" && proof.Verified && proof.Owned &&
		proof.Session == w.Session && proof.Space == w.Space && proof.CWD == w.CWD
	return proof, live
}

func (d *Executor) GetWorkerStatus(id string) (*model.WorkerStatus, error) {
	w, found, err := d.Store.GetWorker(id)
	if err != nil || !found {
		return nil, runtime.ErrUnavailable
	}
	proof, live := d.liveWorker(w)
	out := &model.WorkerStatus{State: w.State, Worker: w.ID, Space: w.Space, Visible: live && proof.Visible}
	if !live && w.State == "attached" {
		out.State = "unknown"
		var diagnostic struct{ Reason string }
		if err := d.Store.Transaction(func(tx *store.Tx) error {
			_, err := tx.Get(store.Diagnostics, "worker-recovery:"+w.ID, &diagnostic)
			return err
		}); err == nil && diagnostic.Reason != "" {
			out.Reason = diagnostic.Reason
		}
	}
	return out, nil
}
