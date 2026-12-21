package execution

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/daemon/team/internal/shared"
	"connie/internal/serverapi"
)

func (d *Executor) StartTask(ctx context.Context, w model.Event) error {
	task := w.TaskData
	if !d.Host.Probe().Exclusive || task.ID == "" || task.Space != w.Space || task.Text == "" {
		return nil
	}
	prior, found, err := d.Store.GetExecution(store.Queue, task.ID)
	if err != nil {
		return err
	}
	if found && prior.Cancel && prior.Claim == "" {
		if _, err := d.claim(ctx, w, "revoke:"+w.ID, object{"revoked_before_start": true}); err != nil {
			return err
		}
		prior.State = "cancelled"
		return d.Store.SaveExecution(store.Queue, prior)
	}
	if found && (prior.State != "queued" && prior.State != "claiming" || prior.Work != "" && prior.Work != w.ID) {
		return nil
	}
	member, found, err := d.Store.GetWorker(task.Worker)
	if err != nil || !found || member.Space != w.Space || member.State != "attached" {
		return err
	}
	wh, ok := d.Host.(managed.WorkerHost)
	if !ok {
		return runtime.ErrUnavailable
	}
	if d.Host.DeferReminder(model.Spec{Session: member.Session}) {
		return nil
	}
	proof, secret, err := wh.Attachment(member.Session)
	if errors.Is(err, runtime.ErrUnavailable) {
		if _, _, liveErr := wh.WorkerGrant(member.Session); errors.Is(liveErr, runtime.ErrBinding) {
			if err := d.resumeWorker(ctx, member); err != nil {
				return err
			}
			proof, secret, err = wh.Attachment(member.Session)
		}
	}
	if err != nil || !proof.Verified || !proof.Owned || proof.Session != member.Session || proof.Space != member.Space ||
		secret == "" || proof.CWD != member.CWD || !allowsTaskDirectory(member.CWD, task.Scope) {
		return nil
	}
	r := model.Execution{ID: task.ID, Space: w.Space, Worker: member.ID, Kind: "task", State: "claiming",
		Spec: model.Spec{Work: w.ID, Task: task.ID, Session: member.Session, CWD: member.CWD}}
	if prior.State == "claiming" {
		if prior.Session != member.Session || prior.CWD != member.CWD {
			return runtime.ErrBinding
		}
		r = prior
	}
	if err = d.Host.Reserve(ctx, r.Spec); err != nil {
		return err
	}
	startCalled := false
	defer func() {
		if !startCalled {
			_ = wh.Release(r.Spec)
		}
	}()
	if err = d.Store.SaveExecution(store.Queue, r); err != nil {
		return err
	}
	claim, err := d.claim(ctx, w, "task:"+w.ID, object{"session_id": member.Session, "input_busy": false, "exclusive_turn": true})
	if err != nil {
		var fault *serverapi.HTTPError
		if errors.As(err, &fault) && fault.Status == http.StatusConflict && fault.Code == "task_cancel_pending" {
			// Executor task claims use the original work ID as the claim ID.
			r.Claim, r.Cancel = w.ID, true
			return d.settleUnstartedTask(r)
		}
		return err
	}
	if claim.State != "claimed" || claim.Task != task.ID || claim.Session != member.Session ||
		r.Claim != "" && r.Claim != claim.Claim || !allowsTaskDirectory(member.CWD, claim.Scope) {
		return runtime.ErrBinding
	}
	r.Claim = claim.Claim
	grant, err := d.TaskCredential(ctx, r, auth.Digest([]byte(secret)))
	if err != nil {
		return err
	}
	spec := r.Spec
	spec.Space, spec.Scope, spec.Text, spec.Credential, spec.Worker = r.Space, claim.Scope, task.Text, grant.Token, member.ID
	spec.MemberEpoch = w.InboxEpoch
	if spec.MemberEpoch == 0 {
		spec.MemberEpoch = max(member.Epoch, 1)
	}
	if w.InboxWorker != "" {
		summary, err := d.Summary(ctx, grant.Token, w.Space, member.ID, w.ID)
		if err != nil {
			return err
		}
		spec.InboxItem, spec.Text = w.ID, shared.WorkerReminder(&w, summary.Count)
	}
	// A claiming row guarantees Start has never been called. Once starting
	// is durable, losing the acknowledgement requires host reconciliation.
	r.State = "starting"
	if err = d.Store.SaveExecution(store.Queue, r); err != nil {
		return err
	}
	startCalled = true
	turn, err := d.Host.Start(ctx, spec)
	if err != nil || !turn.Verified || !turn.Owned || turn.Turn == "" || turn.Claim != r.Claim || turn.Task != r.Task || turn.Session != r.Session {
		r.State = "unknown"
		return shared.UnconfirmedStart(d.Store.StageEvent(store.Queue, r, "unknown", turnEvidence(r)))
	}
	r.Turn, r.State = turn.Turn, "running"
	if err := d.Store.StageEvent(store.Queue, r, "started", turnEvidence(r)); err != nil {
		return err
	}
	d.RegisterCredential(r, grant)
	return nil
}

// Recheck the local path at each claim boundary. The Server checks the
// requested actions against the grant, but cannot resolve local symlinks.
func allowsTaskDirectory(cwd string, raw json.RawMessage) bool {
	var scope model.Scope
	if json.Unmarshal(raw, &scope) != nil || len(scope.Actions) == 0 || !filepath.IsAbs(cwd) {
		return false
	}
	canonical, err := filepath.EvalSymlinks(cwd)
	if err != nil || canonical != cwd {
		return false
	}
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		return false
	}
	for _, root := range scope.Directories {
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil || resolved != root {
			continue
		}
		rel, err := filepath.Rel(root, cwd)
		if err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
}

func (d *Executor) settleUnstartedTask(r model.Execution) error {
	evidence := turnEvidence(r)
	evidence["not_started"] = true
	r.State = "completed"
	return d.Store.StageEvent(store.Queue, r, "failed", evidence)
}

func turnEvidence(r model.Execution) object {
	out := object{"task_id": r.Task, "session_id": r.Session, "claim_id": r.Claim}
	if r.Turn != "" {
		out["turn_id"] = r.Turn
	}
	return out
}

func (d *Executor) CancelTask(ctx context.Context, w model.Event) error {
	if w.Task == "" {
		return nil
	}
	r, found, err := d.Store.GetExecution(store.Queue, w.Task)
	if err != nil {
		return err
	}
	if !found {
		r = model.Execution{ID: w.Task, Space: w.Space, Kind: "cancel", State: "queued"}
	}
	if r.Space != w.Space || r.InterruptSent {
		return nil
	}
	r.Cancel = true
	if err = d.Store.SaveExecution(store.Queue, r); err != nil || r.Turn == "" || r.State != "running" {
		return err
	}
	if err = d.Host.Interrupt(ctx, r.Spec, r.Turn); err != nil {
		return err
	}
	r.InterruptSent = true
	return d.Store.StageEvent(store.Queue, r, "cancel_ack", turnEvidence(r))
}

func (d *Executor) RequestApproval(ctx context.Context, proof model.Evidence, id string, notifyRouter bool) error {
	path := serverapi.Route("spaces", proof.Space, "worker-command-approvals")
	body := object{
		"approval_id": id, "worker_id": proof.Worker, "task_id": proof.Task,
		"claim_id": proof.Claim, "session_id": proof.Session,
	}
	if !notifyRouter {
		body["membership_epoch"] = proof.MemberEpoch
	}
	err := d.Post(ctx, path, id, body, nil)
	var fault *serverapi.HTTPError
	if errors.As(err, &fault) && fault.Status >= 400 && fault.Status < 500 &&
		fault.Status != http.StatusRequestTimeout && fault.Status != http.StatusTooManyRequests {
		return runtime.ErrBinding
	}
	return err
}

// Facts.Save is called under the Agent lock. Commit first, then signal without
// acquiring a session lock or making a network request.
type Facts struct {
	store.HostFacts
	Worker *Executor
}

func (f Facts) Save(proof model.Evidence) error {
	if err := f.HostFacts.Save(proof); err != nil {
		return err
	}
	f.Worker.Completed(proof.Task, proof.Claim)
	return nil
}
