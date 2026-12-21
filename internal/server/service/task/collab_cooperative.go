package task

import (
	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *request) CooperativePrepare() (model.Object, error) {
	b := c.Body
	if !jsonx.Shape(b, map[string]jsonx.Rule{"request_id": protocol.ValidID, "session_id": protocol.ValidID, "membership_epoch": jsonx.Integer(1, 1<<62), "registration_hash": protocol.ValidHash},
		map[string]jsonx.Rule{"cwd": policy.CollabPath}) {
		return nil, model.Invalid
	}
	bcopy := policy.PublicFields(b, "session_id", "membership_epoch", "registration_hash")
	bcopy["space_id"] = c.Params["space"]
	w, err := c.Dependencies.DaemonMembership(bcopy)
	if err != nil {
		return nil, err
	}
	if c.Task == nil {
		if jsonx.Has(c.Space, "deleted_at") && w["state"] != "detached" {
			return nil, model.NotFound
		}
		return c.Dependencies.RegistrationView(w)
	}
	t := c.Task
	if (w["state"] != "attached" && !(w["state"] == "detaching" && jsonx.Str(t, "claim_id") != "")) || t["worker_id"] != w["worker_id"] || t["execution_mode"] != collab.Cooperative ||
		jsonx.Num(t, "membership_epoch") != jsonx.Num(w, "membership_epoch") {
		return nil, model.Forbidden
	}
	if !jsonx.Has(b, "cwd") {
		return model.Object{"scope": t["scope"], "grant": c.Auth["scope"], "cwd": w["cwd"]}, nil
	}
	if b["cwd"] != w["cwd"] ||
		!policy.Narrower(jsonx.Obj(t, "scope"), jsonx.Obj(c.Space, "scope")) {
		return nil, model.Forbidden
	}
	t["execution_checked_until"] = c.Now + 60_000
	return model.Object{"state": "verified"}, dal.CollabSave(c.Tx, dal.Tasks, c.Params["task"], t)
}

func (c *request) CooperativeClaim(w model.Object) (model.Object, error) {
	if !jsonx.Shape(c.Body, map[string]jsonx.Rule{"request_id": protocol.ValidID, "task_id": protocol.ValidID}, nil) {
		return nil, model.Invalid
	}
	tid := jsonx.Str(c.Body, "task_id")
	t, err := dal.CollabGet(c.Tx, dal.Tasks, tid)
	if err != nil {
		return nil, err
	}
	if t["worker_id"] != w["worker_id"] || t["space_id"] != w["space_id"] || t["execution_mode"] != collab.Cooperative ||
		jsonx.Num(t, "membership_epoch") != jsonx.Num(w, "membership_epoch") {
		return nil, model.Forbidden
	}
	if w["state"] != "attached" || policy.TaskTerminal(jsonx.Str(t, "state")) {
		return nil, model.NotReady
	}
	if key := jsonx.Str(t, "claim_id"); key != "" {
		return policy.PublicFields(t, "task_id", "claim_id", "session_id", "state", "execution_mode", "membership_epoch", "instruction", "scope", "cancel_requested"), nil
	}
	if t["state"] != "accepted" || t["cancel_requested"] == true || !jsonx.Has(t, "execution_checked_until") || jsonx.Num(t, "execution_checked_until") <= c.Now ||
		!policy.DispatchableSpace(c.Space["state"]) {
		return nil, model.NotReady
	}
	n, err := c.Dependencies.InFlight(jsonx.Str(w, "worker_id"))
	if err != nil {
		return nil, err
	}
	if n != 0 {
		return nil, model.Conflict
	}
	key := policy.RandomCollabID()
	t["claim_id"], t["state"], t["queued"], t["session_id"] = key, "running", false, w["session_id"]
	t["started_at"] = c.Now
	delete(t, "execution_checked_until")
	cl := model.Object{"claim_id": key, "kind": "task", "state": "started", "execution_mode": collab.Cooperative,
		"daemon_id": w["daemon_id"], "space_id": w["space_id"], "worker_id": w["worker_id"], "membership_epoch": w["membership_epoch"], "task_id": tid}
	if err := dal.CollabSave(c.Tx, dal.Claims, key, cl); err != nil {
		return nil, err
	}
	if err := dal.CollabSave(c.Tx, dal.Tasks, tid, t); err != nil {
		return nil, err
	}
	return policy.PublicFields(t, "task_id", "claim_id", "session_id", "state", "execution_mode", "membership_epoch", "instruction", "scope", "cancel_requested"), nil
}

func (c *request) validateSelfReport(e model.Object) bool {
	t := c.Task
	return jsonx.Shape(e, map[string]jsonx.Rule{"source": jsonx.Enum("self_report"), "task_id": protocol.ValidID, "claim_id": protocol.ValidID, "session_id": protocol.ValidID,
		"membership_epoch": jsonx.Integer(1, 1<<62), "state": jsonx.Enum("succeeded", "failed", "cancelled"), "work_finished": func(v any) bool { return v == true }}, nil) &&
		e["task_id"] == t["task_id"] && e["claim_id"] == t["claim_id"] && e["session_id"] == t["session_id"] &&
		jsonx.Num(e, "membership_epoch") == jsonx.Num(t, "membership_epoch")
}

func (c *request) finishCooperative(e model.Object) error {
	t := c.Task
	cl, err := dal.CollabGet(c.Tx, dal.Claims, jsonx.Str(t, "claim_id"))
	if err != nil {
		return err
	}
	cl["state"] = "completed"
	if err := dal.CollabSave(c.Tx, dal.Claims, jsonx.Str(t, "claim_id"), cl); err != nil {
		return err
	}
	t["state"], t["completion_basis"], t["self_reported_finished"] = e["state"], "self_report", true
	t["finished_at"] = c.Now
	return nil
}

func (c *request) CancelCooperative(t model.Object, reason any) (model.Object, error) {
	t["cancel_requested"] = true
	if jsonx.Str(t, "claim_id") == "" {
		t["state"], t["queued"], t["revoked_before_start"] = "cancelled", false, true
		t["finished_at"] = c.Now
	}
	if err := dal.CollabSave(c.Tx, dal.Tasks, jsonx.Str(t, "task_id"), t); err != nil {
		return nil, err
	}
	work := model.Object{"task_id": t["task_id"], "reason": reason, "state": t["state"], "cooperative_worker_id": t["worker_id"]}
	policy.BindWorkerInbox(work, jsonx.Str(t, "worker_id"), policy.ControlledEpoch(t))
	return c.Dependencies.Notice("cancel", work)
}

func (c *request) CancelCooperativeQueue(w model.Object) error {
	items, err := dal.CooperativeQueue(c.Tx, w["worker_id"])
	if err != nil {
		return err
	}
	for _, t := range items {
		if _, err := c.CancelCooperative(t, "member detached"); err != nil {
			return err
		}
		if _, err := c.Dependencies.Notice("result_available", model.Object{"task_id": t["task_id"], "state": "cancelled", "delivery_state": "queued"}); err != nil {
			return err
		}
	}
	return nil
}
