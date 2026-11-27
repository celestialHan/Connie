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

	"connie/server"
	"connie/server/internal/host"
	"connie/server/internal/localstore"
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
}

type workerHost interface {
	Attachment(string) (host.Evidence, string, error)
	Release(host.Spec) error
	Takeover(context.Context, string) error
	WithinWorkspace(string) bool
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

func (d *Daemon) attachment(ctx context.Context, space, id, session string, scope json.RawMessage) (worker, error) {
	wh, ok := d.Host.(workerHost)
	if !ok {
		return worker{}, host.ErrUnavailable
	}
	proof, secret, err := wh.Attachment(session)
	if err != nil || !proof.Verified || !proof.Owned || !proof.Visible || !proof.Intervenable || proof.Session != session ||
		!wh.WithinWorkspace(proof.CWD) || proof.Space != "" && proof.Space != space || secret == "" {
		return worker{}, host.ErrBinding
	}
	token, err := d.role(ctx, object{"role": "worker", "space_id": space, "session_id": session, "cwd": proof.CWD, "attach_proof_hash": digest([]byte(secret))})
	if err != nil {
		return worker{}, err
	}
	caps := object{"bind_existing": true, "input_busy": true, "exclusive_turn": true}
	var w worker
	if err = d.asRole(ctx, token, http.MethodPost, Route("spaces", space, "attachments"), id, object{
		"tool": "codex", "session_id": session, "cwd": proof.CWD, "attach_proof": secret, "capabilities": caps,
	}, &w); err != nil {
		return worker{}, err
	}
	if w.ID == "" || w.Session != session || w.CWD != proof.CWD || w.Daemon != d.ID || w.Space != space {
		return worker{}, host.ErrBinding
	}
	w.Scope = scope
	if err = d.Store.Transaction(func(t *localstore.Tx) error { return t.Save(localstore.Worker, w.ID, w) }); err != nil {
		return worker{}, err
	}
	return w, d.Host.Refresh(ctx, host.Spec{Session: session, Space: space, Scope: scope}, token)
}

func (d *Daemon) worker(id string) (w worker, found bool, err error) {
	err = d.Store.Transaction(func(t *localstore.Tx) error { var e error; found, e = t.Get(localstore.Worker, id, &w); return e })
	return
}

func (d *Daemon) claim(ctx context.Context, w work, id string, body object) (work, error) {
	body["daemon_id"], body["work_id"] = d.ID, w.ID
	var claim work
	err := d.post(ctx, Route("claims"), id, body, &claim)
	if err == nil && (claim.Claim == "" || claim.Kind != w.Kind || claim.Daemon != d.ID ||
		claim.Space != w.Space || claim.ID != w.ID) {
		err = errors.New("unconfirmed work claim")
	}
	return claim, err
}

func (d *Daemon) spawn(ctx context.Context, w work) error {
	wh, ok := d.Host.(workerHost)
	if !ok || !d.Host.Probe().Visible {
		return nil
	}
	if w.Spawn == "" || w.State != "approved" || w.LaunchState != "not_started" || w.Tool != "codex" ||
		w.Expiry <= time.Now().UnixMilli() || len(w.Ticket) != 64 || !wh.WithinWorkspace(w.CWD) {
		return nil
	}
	if server.CollabSpawnBinding(w.Spawn, w.Space, w.Daemon, w.Role, w.CWD, w.Tool, w.Reason, w.Expiry) != w.Binding {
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
	if err = d.post(ctx, Route("spawns", w.Spawn, "consume"), "consume:"+w.ID, object{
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
	proof, err := d.Host.Launch(ctx, r.Spec)
	if err != nil || !proof.Owned || !proof.Verified || !proof.Visible || !proof.Intervenable || proof.Launch != r.Launch || proof.Session == "" {
		r.State = "unknown"
		return d.stage(localstore.Launch, r, "unknown", object{"launch_id": r.Launch})
	}
	r.Session, r.State = proof.Session, "running"
	evidence := object{"launch_id": r.Launch, "session_id": r.Session}
	if err = d.stage(localstore.Launch, r, "started", evidence); err != nil {
		return err
	}
	r.Seq++
	if err = d.flush(ctx); err != nil {
		return err
	}
	attached, err := d.attachment(ctx, w.Space, "attach-spawn:"+w.Spawn, r.Session, claim.Scope)
	if err != nil {
		r.State = "failed"
		return d.stage(localstore.Launch, r, "failed", object{"launch_id": r.Launch})
	}
	r.Worker, r.State = attached.ID, "completed"
	evidence["worker_id"] = attached.ID
	return d.stage(localstore.Launch, r, "bound", evidence)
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
	if found && prior.State != "queued" {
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
	if err != nil || proof.CWD != worker.CWD || !scopeAllows(worker.CWD, task.Scope) {
		return nil
	}
	r := row{ID: task.ID, Space: w.Space, Worker: worker.ID, Kind: "task", State: "claiming",
		Spec: host.Spec{Work: w.ID, Task: task.ID, Session: worker.Session, CWD: worker.CWD}}
	if err = d.Host.Reserve(ctx, r.Spec); err != nil {
		return err
	}
	if err = d.persist(localstore.Queue, r); err != nil {
		_ = wh.Release(r.Spec)
		return err
	}
	claim, err := d.claim(ctx, w, "task:"+w.ID, object{"session_id": worker.Session, "input_busy": false, "exclusive_turn": true})
	if err != nil {
		var fault *HTTPError
		if errors.As(err, &fault) && (fault.Status == 403 || fault.Status == 409 || fault.Status == 410) {
			_ = wh.Release(r.Spec)
			r.State = "queued"
			return d.persist(localstore.Queue, r)
		}
		return err
	}
	if claim.State != "claimed" || claim.Task != task.ID || claim.Session != worker.Session || !scopeAllows(worker.CWD, claim.Scope) {
		return host.ErrBinding
	}
	r.Claim, r.State = claim.Claim, "starting"
	if err = d.persist(localstore.Queue, r); err != nil {
		return err
	}
	token, err := d.role(ctx, object{"role": "worker", "space_id": r.Space, "session_id": r.Session, "cwd": r.CWD,
		"task_id": r.Task, "claim_id": r.Claim, "attach_proof_hash": digest([]byte(secret))})
	if err != nil {
		return err
	}
	spec := r.Spec
	spec.Space, spec.Scope, spec.Text, spec.Credential = r.Space, claim.Scope, task.Text, token
	turn, err := d.Host.Start(ctx, spec)
	if err != nil || !turn.Verified || !turn.Owned || turn.Turn == "" || turn.Claim != r.Claim || turn.Task != r.Task || turn.Session != r.Session {
		r.State = "unknown"
		return d.stage(localstore.Queue, r, "unknown", r.turn())
	}
	r.Turn, r.State = turn.Turn, "running"
	return d.stage(localstore.Queue, r, "started", r.turn())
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
	if err = d.Host.Interrupt(ctx, r.Spec); err != nil {
		return err
	}
	r.InterruptSent = true
	return d.stage(localstore.Queue, r, "cancel_ack", r.turn())
}
