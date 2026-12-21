package team

import (
	"context"
	"net/http"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/protocol"
	"connie/internal/serverapi"
)

type object = map[string]any

func spawnApproval(w model.Event) protocol.SpawnApproval {
	return protocol.SpawnApproval{
		SpawnID: w.Spawn, SpaceID: w.Space, DaemonID: w.Daemon,
		Role: w.Role, CWD: w.CWD, AgentType: w.AgentType, Reason: w.Reason, ExpiresAt: w.Expiry,
	}
}

// Validate the approval and reserve a single launch before starting the Worker.
func (d *service) launchWorker(ctx context.Context, w model.Event) error {
	if w.Kind != "spawn" {
		return runtime.ErrBinding
	}
	wh, ok := d.host.(WorkerHost)
	if !ok || !d.host.Probe().BackgroundSpawn {
		return nil
	}
	if w.Spawn == "" || w.State != "approved" || w.LaunchState != "not_started" || !runtime.Local().GetAgentTypeInfo(w.AgentType).SupportsControlled ||
		len(w.Ticket) != 64 || !wh.WithinWorkspace(w.CWD) {
		return nil
	}
	if spawnApproval(w).ComputeBindingHash() != w.Binding {
		return nil
	}
	prior, found, err := d.store.GetExecution(store.Launch, w.Spawn)
	if err != nil {
		return err
	}
	if found {
		// The approval ticket was already consumed. Only finish the same verified launch.
		if prior.PendingStartSeq == 0 || prior.State != "running" || prior.Work != w.ID || prior.Space != w.Space ||
			prior.WorkerRole != w.Role || prior.CWD != w.CWD || prior.ControllerGrant != auth.Digest([]byte(d.client.Token)) {
			return nil
		}
		return d.bindSpawn(ctx, wh, w, prior)
	}
	if w.Expiry <= time.Now().UnixMilli() {
		return nil
	}
	d.retries.Mark(w.Space, w.ID)
	claim, err := d.client.ClaimEvent(ctx, w, "spawn:"+w.ID, object{})
	if err != nil {
		return err
	}
	if claim.State != "claimed" || claim.Spawn != w.Spawn {
		return runtime.ErrBinding
	}
	r := model.Execution{ID: w.Spawn, Space: w.Space, State: "consuming", Spec: model.Spec{Work: w.ID, Claim: claim.Claim, CWD: w.CWD, WorkerRole: w.Role}}
	if err = d.store.SaveExecution(store.Launch, r); err != nil {
		return err
	}
	var grant struct {
		Spawn   string `json:"spawn_id"`
		Claim   string `json:"claim_id"`
		Launch  string `json:"launch_id"`
		Outcome string `json:"grant_outcome"`
		State   string `json:"launch_state"`
	}
	if err = d.client.Post(ctx, serverapi.Route("spawns", w.Spawn, "consume"), "consume:"+w.ID, object{
		"daemon_instance_id": d.instance, "claim_id": claim.Claim, "approval_ticket": w.Ticket, "binding_hash": w.Binding,
	}, &grant); err != nil {
		return err
	}
	if grant.Spawn != w.Spawn || grant.Claim != claim.Claim || grant.Outcome != "granted" || grant.State != "claimed" || grant.Launch == "" {
		r.State = "unknown"
		return d.store.SaveExecution(store.Launch, r)
	}
	r.State, r.Launch = "starting", grant.Launch
	if err = d.store.SaveExecution(store.Launch, r); err != nil {
		return err
	}
	spec := r.Spec
	spec.ApprovedSpawn, spec.Space = true, w.Space
	proof, err := d.host.Launch(ctx, spec)
	if err != nil || !proof.Owned || !proof.Verified || proof.Visible || proof.Thread == "" || proof.CWD != r.CWD || proof.Launch != r.Launch || proof.Session == "" {
		r.State = "unknown"
		if err := d.store.StageEvent(store.Launch, r, "unknown", object{"launch_id": r.Launch}); err != nil {
			return err
		}
		return runtime.ErrUnavailable
	}
	r.Session, r.NativeThread, r.State = proof.Session, proof.Thread, "running"
	evidence := object{"launch_id": r.Launch, "session_id": r.Session}
	r.Scope, r.ControllerGrant = claim.Scope, auth.Digest([]byte(d.client.Token))
	if err = d.store.StageStart(store.Launch, &r, evidence); err != nil {
		return err
	}
	return d.bindSpawn(ctx, wh, w, r)
}

func (d *service) bindSpawn(ctx context.Context, wh WorkerHost, w model.Event, r model.Execution) error {
	if err := d.flushClaim(ctx, r.Claim, r.PendingStartSeq); err != nil {
		return err
	}
	r.PendingStartSeq = 0
	evidence := object{"launch_id": r.Launch, "session_id": r.Session}
	// The launch was isolated by spawn ID. Reserve the newly assigned
	// session before its binding becomes visible to task delivery.
	lock := d.sessions.AcquireSession(ctx, w.Space, r.Session)
	if lock == nil {
		return runtime.ErrUnavailable
	}
	defer lock.ReleaseSession()
	attached, err := d.attachSpawn(ctx, wh, w, r)
	if err != nil {
		r.State = "failed"
		return d.store.StageEvent(store.Launch, r, "failed", object{"launch_id": r.Launch})
	}
	r.Worker, r.State = attached.ID, "completed"
	evidence["worker_id"] = attached.ID
	return d.store.StageEvent(store.Launch, r, "bound", evidence)
}

func (d *service) attachSpawn(ctx context.Context, wh WorkerHost, approved model.Event, launch model.Execution) (model.Worker, error) {
	space, spawn := approved.Space, approved.Spawn
	sessionID, scope := launch.Session, launch.Scope
	proof, secret, err := wh.Attachment(sessionID)
	if err != nil || !proof.Verified || !proof.Owned || proof.Session != sessionID ||
		proof.Claim != launch.Claim || proof.Launch != launch.Launch || proof.Thread != launch.NativeThread ||
		proof.CWD != launch.CWD || !wh.WithinWorkspace(proof.CWD) || proof.Space != space || secret == "" {
		return model.Worker{}, runtime.ErrBinding
	}
	token, err := d.client.Role(ctx, object{"role": "worker", "space_id": space, "session_id": sessionID, "cwd": proof.CWD, "attach_proof_hash": auth.Digest([]byte(secret))})
	if err != nil {
		return model.Worker{}, err
	}
	caps := object{"bind_existing": true, "input_busy": true, "exclusive_turn": true}
	body := object{"tool": approved.AgentType, "session_id": sessionID, "cwd": proof.CWD, "attach_proof": secret, "capabilities": caps}
	if proof.SessionName != "" {
		body["session_name"] = proof.SessionName
	}
	var w model.Worker
	if err = d.client.AsRole(ctx, token, http.MethodPost, serverapi.Route("spaces", space, "attachments"), "attach-spawn:"+spawn, body, &w); err != nil {
		return model.Worker{}, err
	}
	if w.ID == "" || w.Session != sessionID || w.CWD != proof.CWD || w.Daemon != d.client.ID || w.Space != space {
		return model.Worker{}, runtime.ErrBinding
	}
	w.Scope = scope
	if err = d.store.Transaction(func(t *store.Tx) error { return t.Save(store.Worker, w.ID, w) }); err != nil {
		return model.Worker{}, err
	}
	return w, d.host.Refresh(ctx, model.Spec{Session: sessionID, Space: space, Scope: scope, Worker: w.ID, MemberEpoch: max(w.Epoch, 1)}, token)
}
