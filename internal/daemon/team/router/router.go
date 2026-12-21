// Package router manages project coordination.
package router

import (
	"context"
	"errors"
	"sync"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/prompt"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/daemon/team/internal/shared"
	"connie/internal/serverapi"
)

type object = map[string]any

// Router manages the local coordinator session for each project.
type Router struct {
	shared.Resources
	Host       managed.Host
	Mode       string
	FlushClaim func(ctx context.Context, claim string, seq int64) error
	slotsMu    sync.Mutex
	starting   map[string]bool
	retries    *shared.Retries
}

func New(cfg shared.RoleConfig) *Router {
	r := &Router{
		Resources: shared.Resources{Client: cfg.Client, Store: cfg.Store},
		retries:   cfg.Retries, Host: cfg.Host, Mode: cfg.Mode, FlushClaim: cfg.FlushClaim,
	}
	if cfg.Hooks != nil {
		cfg.Hooks.ConfigureRouterLoss(r.retries.Lost)
	}
	return r
}

const maxActiveRouters = 3

func (d *Router) wake(ctx context.Context, w model.Event) error {
	if !d.Host.Probe().Resume {
		return nil
	}
	existing, found, err := d.Store.GetExecution(store.Router, w.Space)
	if err != nil {
		return err
	}
	if found && existing.Work == w.ID && existing.PendingStartSeq > 0 {
		if existing.State != "running" || existing.ControllerGrant != auth.Digest([]byte(d.Token)) || existing.CredentialPending {
			return nil
		}
		return d.finishWake(ctx, existing)
	}
	if found && (existing.Work == w.ID || existing.State != "completed") {
		return nil
	}
	release, err := d.reserveSlot(w.Space)
	if err != nil {
		return err
	}
	defer release()
	d.retries.Mark(w.Space, w.ID)
	var claim model.Event
	if err = d.Post(ctx, serverapi.Route("claims"), "wake:"+w.ID, object{"daemon_id": d.ID, "work_id": w.ID}, &claim); err != nil {
		return err
	}
	if claim.Claim == "" || claim.Kind != "wake" || claim.Daemon != d.ID || claim.Space != w.Space || claim.ID != w.ID ||
		claim.State != "claimed" || claim.Session != w.Session {
		return errors.New("unconfirmed Router claim")
	}
	r := model.Execution{
		ID: w.Space, Space: w.Space, State: "starting", ControllerGrant: auth.Digest([]byte(d.Token)),
		Spec: model.Spec{Claim: claim.Claim, Session: claim.Session, Work: w.ID, Space: w.Space, Scope: claim.Scope},
	}
	if err = d.Store.SaveExecution(store.Router, r); err != nil {
		return err
	}
	grant, err := d.RouterCredential(ctx, r.Space, r.Claim)
	if err != nil {
		return err
	}
	spec := r.Spec
	spec.Credential = grant.Token
	proof, startErr := d.Host.StartRouter(ctx, spec)
	if startErr != nil || !proof.Verified || !proof.Owned || proof.Claim != r.Claim || proof.Session == "" ||
		r.Session != "" && r.Session != proof.Session {
		r.State = "unknown"
		return shared.UnconfirmedStart(d.Store.StageEvent(store.Router, r, "unknown", object{}))
	}
	r.State, r.Session = "running", proof.Session
	r.NativeThread = proof.Thread
	evidence := object{"session_id": r.Session}
	if d.Mode == "mock" {
		err = d.Store.StageEvent(store.Router, r, "started", evidence)
	} else {
		err = d.Store.StageStart(store.Router, &r, evidence)
	}
	if err != nil {
		return err
	}
	d.RegisterCredential(r, grant)
	if d.Mode == "mock" {
		return nil
	}
	return d.finishWake(ctx, r)
}

func (d *Router) finishWake(ctx context.Context, r model.Execution) error {
	if err := d.FlushClaim(ctx, r.Claim, r.PendingStartSeq); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Once handed to the host a wake cannot safely be replayed.
	r.PendingStartSeq = 0
	if err := d.Store.SaveExecution(store.Router, r); err != nil {
		return err
	}
	spec := r.Spec
	spec.Space, spec.Work = r.Space, "start:"+r.Work
	_, _ = d.Host.Input(ctx, spec, prompt.Instruction("router.wake"))
	return nil
}

// Reserve before the HTTP claim. Count a start only once when its durable
// execution becomes visible while the host is still starting.
func (d *Router) reserveSlot(space string) (func(), error) {
	d.slotsMu.Lock()
	defer d.slotsMu.Unlock()
	rows, err := d.Store.UnfinishedExecutions(store.Router)
	if err != nil {
		return nil, err
	}
	count := len(d.starting)
	for _, row := range rows {
		if !d.starting[row.ID] {
			count++
		}
	}
	if count >= maxActiveRouters || d.starting[space] {
		return nil, runtime.ErrBusy
	}
	if d.starting == nil {
		d.starting = make(map[string]bool)
	}
	d.starting[space] = true
	return func() { d.slotsMu.Lock(); delete(d.starting, space); d.slotsMu.Unlock() }, nil
}
