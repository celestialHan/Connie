package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
	"connie/internal/pkg/wirejson"
)

type taskData struct {
	ID     string          `json:"task_id"`
	Space  string          `json:"space_id"`
	Worker string          `json:"worker_id"`
	Text   string          `json:"instruction"`
	Scope  json.RawMessage `json:"scope"`
}

type worker struct {
	ID      string          `json:"worker_id"`
	Space   string          `json:"space_id"`
	Session string          `json:"session_id"`
	Daemon  string          `json:"daemon_id"`
	CWD     string          `json:"cwd"`
	State   string          `json:"state"`
	Scope   json.RawMessage `json:"scope"`
	Epoch   int64           `json:"membership_epoch,omitempty"`
}

type workerHost interface {
	Attachment(session string) (host.Evidence, string, error)
	WorkerGrant(session string) (host.Evidence, string, error)
	Release(spec host.Spec) error
	Takeover(ctx context.Context, session string) error
	WithinWorkspace(path string) bool
}

func digest(value []byte) string { sum := sha256.Sum256(value); return hex.EncodeToString(sum[:]) }

func (d *Daemon) asRole(ctx context.Context, token, method, path, id string, body object, out any) error {
	if body != nil {
		body["request_id"] = id
	}
	response, err := d.HTTP.Request(ctx, method, path, token, body, detailLimit)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(response, out)
}

func (d *Daemon) attachment(ctx context.Context, space, id, session, name string, scope json.RawMessage) (worker, error) {
	wh, ok := d.Host.(workerHost)
	if !ok {
		return worker{}, host.ErrUnavailable
	}
	proof, secret, err := wh.Attachment(session)
	if err != nil || !proof.Verified || !proof.Owned || proof.Session != session ||
		!wh.WithinWorkspace(proof.CWD) || proof.Space != "" && proof.Space != space || secret == "" {
		return worker{}, host.ErrBinding
	}
	token, err := d.role(ctx, object{"role": "worker", "space_id": space, "session_id": session, "cwd": proof.CWD, "attach_proof_hash": digest([]byte(secret))})
	if err != nil {
		return worker{}, err
	}
	caps := object{"bind_existing": true, "input_busy": true, "exclusive_turn": true}
	body := object{"tool": "codex", "session_id": session, "cwd": proof.CWD, "attach_proof": secret, "capabilities": caps}
	if name != "" {
		body["display_name"] = name
	} else if proof.SessionName != "" {
		body["session_name"] = proof.SessionName
	}
	var w worker
	if err = d.asRole(ctx, token, http.MethodPost, collabclient.Route("spaces", space, "attachments"), id, body, &w); err != nil {
		return worker{}, err
	}
	if w.ID == "" || w.Session != session || w.CWD != proof.CWD || w.Daemon != d.ID || w.Space != space {
		return worker{}, host.ErrBinding
	}
	w.Scope = scope
	if err = d.Store.Transaction(func(t *localstore.Tx) error { return t.Save(localstore.Worker, w.ID, w) }); err != nil {
		return worker{}, err
	}
	return w, d.Host.Refresh(ctx, host.Spec{Session: session, Space: space, Scope: scope, Worker: w.ID, MemberEpoch: max(w.Epoch, 1)}, token)
}

func (d *Daemon) worker(id string) (w worker, found bool, err error) {
	err = d.Store.Transaction(func(t *localstore.Tx) error { var e error; found, e = t.Get(localstore.Worker, id, &w); return e })
	return
}

func (d *Daemon) claim(ctx context.Context, w work, id string, body object) (work, error) {
	body["daemon_id"], body["work_id"] = d.ID, w.ID
	var claim work
	err := d.post(ctx, collabclient.Route("claims"), id, body, &claim)
	if err == nil && (claim.Claim == "" || claim.Kind != w.Kind || claim.Daemon != d.ID ||
		claim.Space != w.Space || claim.ID != w.ID) {
		err = errors.New("unconfirmed work claim")
	}
	return claim, err
}

func (d *Daemon) spawn(ctx context.Context, w work) error {
	wh, ok := d.Host.(workerHost)
	if !ok || !d.Host.Probe().BackgroundSpawn {
		return nil
	}
	if w.Spawn == "" || w.State != "approved" || w.LaunchState != "not_started" || w.Tool != "codex" ||
		w.Expiry <= time.Now().UnixMilli() || len(w.Ticket) != 64 || !wh.WithinWorkspace(w.CWD) {
		return nil
	}
	if wirejson.CollabSpawnBinding(w.Spawn, w.Space, w.Daemon, w.Role, w.CWD, w.Tool, w.Reason, w.Expiry) != w.Binding {
		return nil
	}
	if _, found, err := d.get(localstore.Launch, w.Spawn); found || err != nil {
		return err
	}
	claim, err := d.claim(ctx, w, "spawn:"+w.ID, object{})
	if err != nil {
		return err
	}
	if claim.State != "claimed" || claim.Spawn != w.Spawn {
		return host.ErrBinding
	}
	r := row{ID: w.Spawn, Space: w.Space, State: "consuming", Spec: host.Spec{Work: w.ID, Claim: claim.Claim, CWD: w.CWD}}
	if err = d.persist(localstore.Launch, r); err != nil {
		return err
	}
	var grant struct {
		Spawn   string `json:"spawn_id"`
		Claim   string `json:"claim_id"`
		Launch  string `json:"launch_id"`
		Outcome string `json:"grant_outcome"`
		State   string `json:"launch_state"`
	}
	if err = d.post(ctx, collabclient.Route("spawns", w.Spawn, "consume"), "consume:"+w.ID, object{
		"daemon_instance_id": d.Instance, "claim_id": claim.Claim, "approval_ticket": w.Ticket, "binding_hash": w.Binding,
	}, &grant); err != nil {
		return err
	}
	if grant.Spawn != w.Spawn || grant.Claim != claim.Claim || grant.Outcome != "granted" || grant.State != "claimed" || grant.Launch == "" {
		r.State = "unknown"
		return d.persist(localstore.Launch, r)
	}
	r.State, r.Launch = "starting", grant.Launch
	if err = d.persist(localstore.Launch, r); err != nil {
		return err
	}
	spec := r.Spec
	spec.ApprovedSpawn = true
	proof, err := d.Host.Launch(ctx, spec)
	if err != nil || !proof.Owned || !proof.Verified || proof.Visible || proof.Intervenable || proof.Thread == "" || proof.CWD != r.CWD || proof.Launch != r.Launch || proof.Session == "" {
		r.State = "unknown"
		return d.stage(localstore.Launch, r, "unknown", object{"launch_id": r.Launch})
	}
	r.Session, r.NativeThread, r.State = proof.Session, proof.Thread, "running"
	evidence := object{"launch_id": r.Launch, "session_id": r.Session}
	if err = d.stage(localstore.Launch, r, "started", evidence); err != nil {
		return err
	}
	r.Seq++
	if err = d.flush(ctx); err != nil {
		return err
	}
	attached, err := d.attachment(ctx, w.Space, "attach-spawn:"+w.Spawn, r.Session, "", claim.Scope)
	if err != nil {
		r.State = "failed"
		return d.stage(localstore.Launch, r, "failed", object{"launch_id": r.Launch})
	}
	r.Worker, r.State = attached.ID, "completed"
	evidence["worker_id"] = attached.ID
	return d.stage(localstore.Launch, r, "bound", evidence)
}

func (d *Daemon) resumeWorker(ctx context.Context, w worker) error {
	runtime, ok := d.Host.(interface {
		ResumeWorker(ctx context.Context, spec host.Spec, thread string) (host.Evidence, error)
	})
	if !ok || time.Now().Before(d.workerRetryAt[w.ID]) {
		return host.ErrUnavailable
	}
	if d.workerRetryAt == nil {
		d.workerRetryAt = make(map[string]time.Time)
	}
	d.workerRetryAt[w.ID] = time.Now().Add(10 * time.Second)
	launch, err := d.workerLaunch(w)
	if err != nil {
		return err
	}
	thread, err := d.workerThread(w, launch)
	if err != nil {
		return err
	}
	spec := host.Spec{Launch: launch.Launch, Session: w.Session, Space: w.Space, CWD: w.CWD, Scope: w.Scope, ApprovedSpawn: true}
	deadline, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	proof, err := runtime.ResumeWorker(deadline, spec, thread)
	if err != nil {
		if errors.Is(err, agentadapter.ErrRejected) {
			if err := d.Store.Transaction(func(tx *localstore.Tx) error {
				return tx.Save(localstore.Diagnostics, "worker-recovery:"+w.ID, object{"reason": "worker_resume_rejected"})
			}); err != nil {
				return err
			}
			return host.ErrUnavailable
		}
		return err
	}
	if !proof.Owned || !proof.Verified || proof.Visible || proof.Intervenable || proof.Thread != thread ||
		proof.Session != w.Session || proof.Launch != launch.Launch || proof.CWD != w.CWD || proof.Space != w.Space {
		return host.ErrUnavailable
	}
	delete(d.workerRetryAt, w.ID)
	if launch.NativeThread == "" {
		launch.NativeThread = thread
		if err := d.persist(localstore.Launch, launch); err != nil {
			return err
		}
	}
	return d.Store.Transaction(func(tx *localstore.Tx) error {
		return tx.Remove(localstore.Diagnostics, "worker-recovery:"+w.ID)
	})
}

func (d *Daemon) workerLaunch(w worker) (row, error) {
	records, err := d.Store.Rows(localstore.Launch)
	if err != nil {
		return row{}, err
	}
	var launch row
	for _, record := range records {
		var candidate row
		if err := json.Unmarshal(record.JSON, &candidate); err != nil {
			return row{}, err
		}
		if candidate.State != "completed" || candidate.Worker != w.ID || candidate.Space != w.Space ||
			candidate.Session != w.Session || candidate.CWD != w.CWD || candidate.Launch == "" {
			continue
		}
		if launch.ID != "" {
			return row{}, host.ErrUnavailable
		}
		launch = candidate
	}
	if launch.ID == "" || w.Daemon != d.ID {
		return row{}, host.ErrUnavailable
	}
	return launch, nil
}

func (d *Daemon) workerThread(w worker, launch row) (string, error) {
	records, err := d.Store.Rows(localstore.Queue)
	if err != nil {
		return "", err
	}
	thread := launch.NativeThread
	for _, record := range records {
		var task row
		if err := json.Unmarshal(record.JSON, &task); err != nil {
			return "", err
		}
		if task.Worker != w.ID || task.Space != w.Space || task.Session != w.Session || task.CWD != w.CWD || task.Claim == "" {
			continue
		}
		switch task.State {
		case "starting", "running", "unknown":
			// This task may have started before the binding was lost.
			return "", host.ErrUnavailable
		case "completed":
			if launch.NativeThread != "" || task.Turn == "" {
				continue
			}
			// Older launches can only be identified by an exact, durable
			// task receipt. Workers may share a workspace directory.
			proof, err := (hostFacts{d.Store}).Load(task.Claim)
			if err != nil && !errors.Is(err, host.ErrUnavailable) {
				return "", err
			}
			if err != nil || !proof.Verified || !proof.Owned || proof.Thread == "" ||
				proof.Space != w.Space || proof.Session != w.Session || proof.CWD != w.CWD || proof.Launch != launch.Launch ||
				proof.Claim != task.Claim || proof.Task != task.Task || proof.Turn != task.Turn {
				continue
			}
			if thread != "" && thread != proof.Thread {
				return "", host.ErrUnavailable
			}
			thread = proof.Thread
		}
	}
	if thread == "" {
		return "", host.ErrUnavailable
	}
	return thread, nil
}

func (d *Daemon) dispatch(ctx context.Context, w work) error {
	task := w.TaskData
	if !d.Host.Probe().Exclusive || task.ID == "" || task.Space != w.Space || task.Text == "" {
		return nil
	}
	prior, found, err := d.get(localstore.Queue, task.ID)
	if err != nil {
		return err
	}
	if found && prior.Cancel && prior.Claim == "" {
		if _, err := d.claim(ctx, w, "revoke:"+w.ID, object{"revoked_before_start": true}); err != nil {
			return err
		}
		prior.State = "cancelled"
		return d.persist(localstore.Queue, prior)
	}
	if found && (prior.State != "queued" && prior.State != "claiming" || prior.Work != "" && prior.Work != w.ID) {
		return nil
	}
	worker, found, err := d.worker(task.Worker)
	if err != nil || !found || worker.Space != w.Space || worker.State != "attached" {
		return err
	}
	wh, ok := d.Host.(workerHost)
	if !ok {
		return host.ErrUnavailable
	}
	proof, secret, err := wh.Attachment(worker.Session)
	if errors.Is(err, host.ErrUnavailable) {
		if _, _, liveErr := wh.WorkerGrant(worker.Session); errors.Is(liveErr, host.ErrBinding) {
			if err := d.resumeWorker(ctx, worker); err != nil {
				return err
			}
			proof, secret, err = wh.Attachment(worker.Session)
		}
	}
	if err != nil || !proof.Verified || !proof.Owned || proof.Session != worker.Session || proof.Space != worker.Space ||
		secret == "" || proof.CWD != worker.CWD || !scopeAllows(worker.CWD, task.Scope) {
		return nil
	}
	r := row{ID: task.ID, Space: w.Space, Worker: worker.ID, Kind: "task", State: "claiming",
		Spec: host.Spec{Work: w.ID, Task: task.ID, Session: worker.Session, CWD: worker.CWD}}
	if prior.State == "claiming" {
		if prior.Session != worker.Session || prior.CWD != worker.CWD {
			return host.ErrBinding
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
	if err = d.persist(localstore.Queue, r); err != nil {
		return err
	}
	claim, err := d.claim(ctx, w, "task:"+w.ID, object{"session_id": worker.Session, "input_busy": false, "exclusive_turn": true})
	if err != nil {
		var fault *collabclient.HTTPError
		if errors.As(err, &fault) && fault.Status == http.StatusConflict && fault.Code == "task_cancel_pending" {
			// Controlled task claims use the original work ID as the claim ID.
			r.Claim, r.Cancel = w.ID, true
			return d.settleUnstartedTask(r)
		}
		return err
	}
	if claim.State != "claimed" || claim.Task != task.ID || claim.Session != worker.Session ||
		r.Claim != "" && r.Claim != claim.Claim || !scopeAllows(worker.CWD, claim.Scope) {
		return host.ErrBinding
	}
	r.Claim = claim.Claim
	token, err := d.role(ctx, object{"role": "worker", "space_id": r.Space, "session_id": r.Session, "cwd": r.CWD,
		"task_id": r.Task, "claim_id": r.Claim, "attach_proof_hash": digest([]byte(secret))})
	if err != nil {
		return err
	}
	spec := r.Spec
	spec.Space, spec.Scope, spec.Text, spec.Credential, spec.Worker = r.Space, claim.Scope, task.Text, token, worker.ID
	spec.MemberEpoch = w.InboxEpoch
	if spec.MemberEpoch == 0 {
		spec.MemberEpoch = max(worker.Epoch, 1)
	}
	if w.InboxWorker != "" {
		spec.InboxItem, spec.Text = w.ID, managedInboxReminder(w, task.Text)+" Follow the task instructions and the session's command approval policy, then call report when finished."
	}
	// A claiming row guarantees Start has never been called. Once starting
	// is durable, losing the acknowledgement requires host reconciliation.
	r.State = "starting"
	if err = d.persist(localstore.Queue, r); err != nil {
		return err
	}
	startCalled = true
	turn, err := d.Host.Start(ctx, spec)
	if err != nil || !turn.Verified || !turn.Owned || turn.Turn == "" || turn.Claim != r.Claim || turn.Task != r.Task || turn.Session != r.Session {
		r.State = "unknown"
		return d.stage(localstore.Queue, r, "unknown", r.turn())
	}
	r.Turn, r.State = turn.Turn, "running"
	return d.stage(localstore.Queue, r, "started", r.turn())
}

// Earlier Go daemons could mark an unacknowledged claim unknown before
// assigning a claim ID. Start always required a durable claim ID.
func (r *row) restoreUnconfirmedClaim() {
	if r.Kind == "task" && r.State == "unknown" && r.Claim == "" && r.Work != "" && r.Turn == "" {
		r.State = "claiming"
	}
}

func (d *Daemon) releaseUnstartedTask(spec host.Spec) error {
	if h, ok := d.Host.(workerHost); ok {
		if err := h.Release(spec); err != nil && !errors.Is(err, host.ErrBusy) && !errors.Is(err, host.ErrUnavailable) {
			return err
		}
	}
	return nil
}

func (d *Daemon) recoverUnstartedTask(ctx context.Context, r row, w work) error {
	if err := d.releaseUnstartedTask(r.Spec); err != nil {
		return err
	}
	member, found, err := d.worker(r.Worker)
	if err != nil {
		return err
	}
	binding, err := d.Host.Inspect(ctx, r.Session)
	if w.State == "claimed" && !r.Cancel && found && member.State == "attached" &&
		member.Session == r.Session && member.Space == r.Space && member.CWD == r.CWD && scopeAllows(r.CWD, w.Scope) &&
		err == nil && binding.Verified && binding.Owned && binding.Session == r.Session && binding.CWD == r.CWD {
		return d.persist(localstore.Queue, r)
	}
	// A claiming row precedes the durable Start boundary. A lost Worker,
	// cancellation, or stale grant can be settled without a native turn.
	return d.settleUnstartedTask(r)
}

func (d *Daemon) settleUnstartedTask(r row) error {
	evidence := r.turn()
	evidence["not_started"] = true
	r.State = "completed"
	return d.stage(localstore.Queue, r, "failed", evidence)
}

func (r row) turn() object {
	out := object{"task_id": r.Task, "session_id": r.Session, "claim_id": r.Claim}
	if r.Turn != "" {
		out["turn_id"] = r.Turn
	}
	return out
}

func scopeAllows(cwd string, raw json.RawMessage) bool {
	var scope struct {
		Directories []string
		Actions     []string
	}
	if json.Unmarshal(raw, &scope) != nil || len(scope.Actions) == 0 {
		return false
	}
	canonical, err := filepath.EvalSymlinks(cwd)
	if err != nil || cwd != canonical {
		return false
	}
	for _, root := range scope.Directories {
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil || resolved != root {
			continue
		}
		rel, err := filepath.Rel(root, cwd)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			return true
		}
	}
	return false
}

func (d *Daemon) cancelTask(ctx context.Context, w work) error {
	if w.Task == "" {
		return nil
	}
	r, found, err := d.get(localstore.Queue, w.Task)
	if err != nil {
		return err
	}
	if !found {
		r = row{ID: w.Task, Space: w.Space, Kind: "cancel", State: "queued"}
	}
	if r.Space != w.Space || r.InterruptSent {
		return nil
	}
	r.Cancel = true
	if err = d.persist(localstore.Queue, r); err != nil || r.Turn == "" || r.State != "running" {
		return err
	}
	if err = d.Host.Interrupt(ctx, r.Spec, r.Turn); err != nil {
		return err
	}
	r.InterruptSent = true
	return d.stage(localstore.Queue, r, "cancel_ack", r.turn())
}

func (d *Daemon) workerStatus(ctx context.Context, id string, intervene bool) (object, int) {
	w, found, err := d.worker(id)
	if err != nil || !found {
		return object{"code": "not_ready"}, 409
	}
	var proof host.Evidence
	var live bool
	wh, ok := d.Host.(workerHost)
	if ok && w.State == "attached" {
		var secret string
		proof, secret, err = wh.WorkerGrant(w.Session)
		live = err == nil && secret != "" && proof.Verified && proof.Owned &&
			proof.Session == w.Session && proof.Space == w.Space && proof.CWD == w.CWD
	}
	visible, intervenable := live && proof.Visible, live && proof.Intervenable
	if intervene {
		if !live {
			return object{"code": "not_ready"}, 409
		}
		if !intervenable {
			return object{"code": "not_intervenable"}, 409
		}
		if wh.Takeover(ctx, w.Session) != nil {
			return object{"code": "not_ready"}, 409
		}
		return object{"state": "accepted", "worker_id": w.ID}, 200
	}
	out := object{"state": w.State, "worker_id": w.ID, "space_id": w.Space, "visible": visible, "intervenable": intervenable}
	if !live && w.State == "attached" {
		out["state"] = "unknown"
		var diagnostic struct{ Reason string }
		if err := d.Store.Transaction(func(tx *localstore.Tx) error {
			_, err := tx.Get(localstore.Diagnostics, "worker-recovery:"+w.ID, &diagnostic)
			return err
		}); err == nil && diagnostic.Reason != "" {
			out["reason"] = diagnostic.Reason
		}
	}
	return out, 200
}
