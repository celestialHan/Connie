package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/identity"
	"connie/internal/local/localstore"
)

type hostFacts struct{ store *localstore.Store }

func (f hostFacts) Save(proof host.Evidence) error {
	if proof.Claim == "" || proof.Task == "" || proof.Turn == "" || !proof.Verified || !proof.Owned {
		return host.ErrBinding
	}
	return f.store.Transaction(func(t *localstore.Tx) error {
		var old host.Evidence
		found, err := t.Get(localstore.Host, "native:"+proof.Claim, &old)
		if err != nil {
			return err
		}
		if found && (old.Turn != proof.Turn || old.State != proof.State || old.Summary != proof.Summary) {
			return host.ErrBinding
		}
		return t.Save(localstore.Host, "native:"+proof.Claim, proof)
	})
}

func (f hostFacts) Load(claim string) (proof host.Evidence, err error) {
	err = f.store.Transaction(func(t *localstore.Tx) error {
		found, err := t.Get(localstore.Host, "native:"+claim, &proof)
		if err != nil {
			return err
		}
		if found {
			return nil
		}
		var legacy struct {
			host.Evidence
			Thread   string `json:"native_thread_id"`
			Instance string `json:"host_instance_id"`
			PID      int    `json:"host_pid"`
		}
		found, err = t.Get(localstore.Host, "task:"+claim, &legacy)
		if err != nil {
			return err
		}
		if !found || !legacy.Verified || legacy.Claim != claim || legacy.Thread == "" || legacy.Instance == "" || legacy.PID < 2 ||
			!slices.Contains([]string{"succeeded", "failed", "cancelled"}, legacy.State) {
			return host.ErrUnavailable
		}
		proof = legacy.Evidence
		proof.Owned, proof.Thread, proof.Source = true, legacy.Thread, "legacy_codex_fact"
		return nil
	})
	return
}

func (d *Daemon) completeTasks(ctx context.Context) error {
	rows, err := d.Store.Rows(localstore.Queue)
	if err != nil {
		return err
	}
	for _, record := range rows {
		var r row
		if err = json.Unmarshal(record.JSON, &r); err != nil {
			return err
		}
		if r.Claim == "" || r.Task == "" || r.State == "completed" {
			continue
		}
		proof, err := d.Host.Reconcile(ctx, r.Spec)
		if (err != nil || !r.hasTerminalProof(proof)) && r.State == "unknown" && r.Turn != "" {
			proof, err = d.recoverInterruptedTask(ctx, r)
		}
		if err != nil || !r.hasTerminalProof(proof) {
			continue
		}
		r.Turn = proof.Turn
		if r.State == "starting" {
			r.State = "running"
			if err = d.stage(localstore.Queue, r, "started", r.turn()); err != nil {
				return err
			}
			r.Seq++
		}
		if r.CWD == "" && r.Worker != "" {
			member, found, err := d.worker(r.Worker)
			if err != nil {
				return err
			}
			if found && member.Session == r.Session && member.Space == r.Space {
				r.CWD = member.CWD
			}
		}
		evidence := r.turn()
		evidence["state"], evidence["verified"] = proof.State, true
		raw, err := json.Marshal(evidence)
		if err != nil {
			return err
		}
		if proof.Summary == "" {
			err = d.Store.ObserveStoppedWithoutResult(r.Claim, raw)
		} else {
			err = d.Store.ObserveCompletion(r.Claim, "stopped", raw)
		}
		if err != nil {
			return err
		}
		if r.State != "stopped" {
			kind := "stopped"
			if r.State == "unknown" {
				kind = "reconcile"
			}
			r.State = "stopped"
			if err = d.stage(localstore.Queue, r, kind, evidence); err != nil {
				return err
			}
			r.Seq++
		}
		if proof.Summary != "" {
			token, err := d.role(ctx, object{"role": "worker", "space_id": r.Space, "session_id": r.Session, "cwd": r.CWD,
				"task_id": r.Task, "claim_id": r.Claim})
			if err != nil {
				continue
			}
			result := object{"kind": "result", "summary": proof.Summary, "evidence": evidence}
			path := collabclient.Route("spaces", r.Space, "tasks", r.Task, "reports")
			err = d.asRole(ctx, token, http.MethodPost, path, digest([]byte("codex-result-append:"+r.Claim)), result, nil)
			var fault *collabclient.HTTPError
			if errors.As(err, &fault) && fault.Status == http.StatusBadRequest && fault.Code == "invalid_request" {
				// Older servers require an explicit sequence. Keep their original request key for retries.
				result["seq"] = 1
				err = d.asRole(ctx, token, http.MethodPost, path, digest([]byte("codex-result:"+r.Claim)), result, nil)
			}
			if err != nil {
				continue
			}
			summary, err := json.Marshal(object{"summary": proof.Summary, "evidence": evidence})
			if err != nil {
				return err
			}
			if err = d.Store.ObserveCompletion(r.Claim, "result", summary); err != nil {
				return err
			}
		}
		var ack object
		var settled bool
		if err = d.Store.Transaction(func(t *localstore.Tx) error {
			var err error
			settled, err = t.Get(localstore.Events, r.Claim+":"+strconv.FormatInt(r.Seq, 10), &ack)
			return err
		}); err != nil {
			return err
		}
		if !settled {
			continue
		}
		if h, ok := d.Host.(workerHost); ok {
			if err = h.Release(r.Spec); err != nil && !errors.Is(err, host.ErrUnavailable) {
				continue
			}
		}
		if err = d.Store.ConfirmRelease(r.Claim); err != nil {
			return err
		}
		r.State = "completed"
		delete(d.taskRecoveryAt, r.Claim)
		if err = d.persist(localstore.Queue, r); err != nil {
			return err
		}
	}
	return nil
}

func (r row) hasTerminalProof(proof host.Evidence) bool {
	return proof.Verified && proof.Owned && proof.Claim == r.Claim && proof.Task == r.Task &&
		proof.Session == r.Session && proof.Turn != "" && (r.Turn == "" || proof.Turn == r.Turn) &&
		slices.Contains([]string{"succeeded", "failed", "cancelled"}, proof.State)
}

func (d *Daemon) recoverInterruptedTask(ctx context.Context, task row) (host.Evidence, error) {
	runtime, ok := d.Host.(interface {
		RecoverInterruptedWorker(ctx context.Context, spec host.Spec, thread, turn string) (host.Evidence, error)
	})
	if !ok || task.Worker == "" || time.Now().Before(d.taskRecoveryAt[task.Claim]) {
		return host.Evidence{}, host.ErrUnavailable
	}
	if d.taskRecoveryAt == nil {
		d.taskRecoveryAt = make(map[string]time.Time)
	}
	d.taskRecoveryAt[task.Claim] = time.Now().Add(10 * time.Second)
	member, found, err := d.worker(task.Worker)
	if err != nil {
		return host.Evidence{}, err
	}
	if !found || member.ID != task.Worker || member.Session != task.Session ||
		member.Space != task.Space || member.CWD == "" || (task.CWD != "" && member.CWD != task.CWD) {
		return host.Evidence{}, host.ErrBinding
	}
	launch, err := d.workerLaunch(member)
	if err != nil {
		return host.Evidence{}, err
	}
	if launch.NativeThread == "" || (task.Launch != "" && task.Launch != launch.Launch) {
		return host.Evidence{}, host.ErrBinding
	}
	spec := task.Spec
	spec.Space, spec.Launch, spec.CWD = task.Space, launch.Launch, member.CWD
	return runtime.RecoverInterruptedWorker(ctx, spec, launch.NativeThread, task.Turn)
}

func (d *Daemon) hostTool(ctx context.Context, proof host.Evidence, token, callID, name string, args map[string]string) (any, error) {
	space := proof.Space
	if space == "" {
		return nil, host.ErrBinding
	}
	path := collabclient.Route("spaces", space)
	method := http.MethodGet
	var body object
	switch name {
	case "inbox":
		offset, err := strconv.Atoi(args["offset"])
		if err != nil || offset < 0 {
			return nil, host.ErrBinding
		}
		return d.workerInboxTool(ctx, proof, token, args["item"], args["action"], offset)
	case "context":
		if proof.InboxItem != "" {
			return d.workerInboxTool(ctx, proof, token, proof.InboxItem, "read", proof.InboxOffset)
		}
	case "space":
	case "workers":
		path += "/workers"
	case "log":
		return d.routerLogPage(ctx, token, path+"/log", args["after"])
	case "spawn":
		path += "/spawns"
		body = object{"role": args["role"], "cwd": args["cwd"], "tool": args["tool"], "reason": args["reason"]}
		if proof.InboxItem != "" {
			body["source_item_id"] = proof.InboxItem
		}
	case "dispatch":
		path += "/tasks"
		body = object{"worker_id": args["worker"], "instruction": args["instruction"], "scope": proof.Scope}
	case "steer", "cancel":
		path = collabclient.Route("spaces", space, "tasks", args["task"], name)
		if name == "steer" {
			body = object{"instruction": args["instruction"]}
		} else {
			body = object{"reason": args["reason"]}
		}
	case "ask":
		return d.controlledSession(ctx, sessionCommand{
			Op: "controlled_send", Space: space, Worker: proof.Worker, Session: proof.Session,
			Request: digest([]byte(proof.Session + ":" + proof.Turn + ":" + callID + ":ask")), Text: args["text"],
		})
	case "finish":
		path += "/finish"
		body = object{"summary": args["summary"]}
	case "workspace_list":
		if !scopeAllows(proof.CWD, proof.Scope) {
			return nil, host.ErrBinding
		}
		f, err := os.Open(proof.CWD)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		rows, err := f.ReadDir(100)
		if err != nil && len(rows) == 0 {
			return nil, err
		}
		result := make([]string, 0, len(rows))
		for _, row := range rows {
			if row.Type().IsRegular() {
				result = append(result, row.Name())
			}
		}
		return object{"sample": result}, nil
	default:
		return nil, host.ErrUnavailable
	}
	if body != nil {
		method = http.MethodPost
	}
	rawKey, _ := json.Marshal([]any{proof.Session, proof.Turn, callID, name, args})
	var result json.RawMessage
	if err := d.asRole(ctx, token, method, path, digest(rawKey), body, &result); err != nil {
		return nil, err
	}
	if name == "finish" {
		var finished struct {
			Space string `json:"space_id"`
			State string `json:"state"`
		}
		if json.Unmarshal(result, &finished) != nil || finished.Space != space || finished.State != "finished" {
			return nil, host.ErrBinding
		}
		if err := d.finishRouter(space, proof.Claim, proof.Session); err != nil {
			return nil, err
		}
	}
	if len(result) > host.MaxToolResultBytes {
		return nil, host.ErrUnavailable
	}
	return result, nil
}

func (d *Daemon) openSession(ctx context.Context, cwd string) (any, error) {
	if !filepath.IsAbs(cwd) {
		return nil, host.ErrBinding
	}
	proof, err := d.Host.Launch(ctx, host.Spec{Launch: identity.ID(), CWD: cwd})
	if err != nil {
		return nil, err
	}
	value := object{"state": "open", "host_mode": d.Mode, "session_id": proof.Session,
		"launch_id": proof.Launch, "visible": proof.Visible, "intervenable": proof.Intervenable, "cwd": proof.CWD}
	err = d.Store.Transaction(func(t *localstore.Tx) error { return t.Save(localstore.Sessions, proof.Session, value) })
	return value, err
}

// finishRouter checks the identity again inside the transaction because native
// tool calls can finish while the daemon is polling.
func (d *Daemon) finishRouter(space, claim, session string) error {
	var finished row
	err := d.Store.Transaction(func(t *localstore.Tx) error {
		var r row
		found, err := t.Get(localstore.Router, space, &r)
		if err != nil || !found || r.Claim != claim || r.Session != session {
			return err
		}
		finished = r
		r.State, r.CredentialPending = "completed", false
		return t.Save(localstore.Router, space, r)
	})
	if err == nil && finished.Claim != "" {
		if runtime, ok := d.Host.(interface{ RetireRouter(spec host.Spec) }); ok {
			finished.Spec.Space = space
			runtime.RetireRouter(finished.Spec)
		}
	}
	return err
}
