package task

import (
	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *Request) CooperativePrepare() (model.Object, error) {
	b := c.Body
	if !wirejson.Shape(b, map[string]wirejson.Rule{"request_id": wirejson.ID, "session_id": wirejson.ID, "membership_epoch": wirejson.Integer(1, 1<<62), "registration_hash": wirejson.Hash},
		map[string]wirejson.Rule{"cwd": collab.CollabPath}) {
		return nil, model.Invalid
	}
	bcopy := collab.PublicFields(b, "session_id", "membership_epoch", "registration_hash")
	bcopy["space_id"] = c.Params["space"]
	w, err := c.Dependencies.DaemonMembership(bcopy)
	if err != nil {
		return nil, err
	}
	if c.Task == nil {
		if wirejson.Has(c.Space, "deleted_at") && w["state"] != "detached" {
			return nil, model.NotFound
		}
		return c.Dependencies.RegistrationView(w)
	}
	t := c.Task
	if (w["state"] != "attached" && !(w["state"] == "detaching" && wirejson.Str(t, "claim_id") != "")) || t["worker_id"] != w["worker_id"] || t["execution_mode"] != collab.Cooperative ||
		wirejson.Num(t, "membership_epoch") != wirejson.Num(w, "membership_epoch") {
		return nil, model.Forbidden
	}
	if !wirejson.Has(b, "cwd") {
		return model.Object{"scope": t["scope"], "grant": c.Auth["scope"], "cwd": w["cwd"]}, nil
	}
	if b["cwd"] != w["cwd"] || !collab.Within(wirejson.Str(w, "cwd"), wirejson.Obj(t, "scope")) ||
		!collab.Narrower(wirejson.Obj(t, "scope"), wirejson.Obj(c.Space, "scope")) {
		return nil, model.Forbidden
	}
	t["execution_checked_until"] = c.Now + 60_000
	return model.Object{"state": "verified"}, dal.CollabSave(c.Tx, dal.Tasks, c.Params["task"], t)
}

func (c *Request) CooperativeClaim(w model.Object) (model.Object, error) {
	if !wirejson.Shape(c.Body, map[string]wirejson.Rule{"request_id": wirejson.ID, "task_id": wirejson.ID}, nil) {
		return nil, model.Invalid
	}
	tid := wirejson.Str(c.Body, "task_id")
	t, err := dal.CollabGet(c.Tx, dal.Tasks, tid)
	if err != nil {
		return nil, err
	}
	if t["worker_id"] != w["worker_id"] || t["space_id"] != w["space_id"] || t["execution_mode"] != collab.Cooperative ||
		wirejson.Num(t, "membership_epoch") != wirejson.Num(w, "membership_epoch") {
		return nil, model.Forbidden
	}
	if w["state"] != "attached" || collab.TaskTerminal(wirejson.Str(t, "state")) {
		return nil, model.NotReady
	}
	if key := wirejson.Str(t, "claim_id"); key != "" {
		return collab.PublicFields(t, "task_id", "claim_id", "session_id", "state", "execution_mode", "membership_epoch", "instruction", "scope", "cancel_requested"), nil
	}
	if t["state"] != "accepted" || t["cancel_requested"] == true || !wirejson.Has(t, "execution_checked_until") || wirejson.Num(t, "execution_checked_until") <= c.Now ||
		!collab.DispatchableSpace(c.Space["state"]) {
		return nil, model.NotReady
	}
	n, err := c.Dependencies.InFlight(wirejson.Str(w, "worker_id"))
	if err != nil {
		return nil, err
	}
	if n != 0 {
		return nil, model.Conflict
	}
	key := collab.RandomCollabID()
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
	return collab.PublicFields(t, "task_id", "claim_id", "session_id", "state", "execution_mode", "membership_epoch", "instruction", "scope", "cancel_requested"), nil
}

func (c *Request) ValidateSelfReport(e model.Object) bool {
	t := c.Task
	return wirejson.Shape(e, map[string]wirejson.Rule{"source": wirejson.Enum("self_report"), "task_id": wirejson.ID, "claim_id": wirejson.ID, "session_id": wirejson.ID,
		"membership_epoch": wirejson.Integer(1, 1<<62), "state": wirejson.Enum("succeeded", "failed", "cancelled"), "work_finished": func(v any) bool { return v == true }}, nil) &&
		e["task_id"] == t["task_id"] && e["claim_id"] == t["claim_id"] && e["session_id"] == t["session_id"] &&
		wirejson.Num(e, "membership_epoch") == wirejson.Num(t, "membership_epoch")
}

func (c *Request) FinishCooperative(e model.Object) error {
	t := c.Task
	cl, err := dal.CollabGet(c.Tx, dal.Claims, wirejson.Str(t, "claim_id"))
	if err != nil {
		return err
	}
	cl["state"] = "completed"
	if err := dal.CollabSave(c.Tx, dal.Claims, wirejson.Str(t, "claim_id"), cl); err != nil {
		return err
	}
	t["state"], t["completion_basis"], t["self_reported_finished"] = e["state"], "self_report", true
	t["finished_at"] = c.Now
	return nil
}

func (c *Request) CancelCooperative(t model.Object, reason any) (model.Object, error) {
	t["cancel_requested"] = true
	if wirejson.Str(t, "claim_id") == "" {
		t["state"], t["queued"], t["revoked_before_start"] = "cancelled", false, true
		t["finished_at"] = c.Now
	}
	if err := dal.CollabSave(c.Tx, dal.Tasks, wirejson.Str(t, "task_id"), t); err != nil {
		return nil, err
	}
	work := model.Object{"task_id": t["task_id"], "reason": reason, "state": t["state"], "cooperative_worker_id": t["worker_id"]}
	collab.BindWorkerInbox(work, wirejson.Str(t, "worker_id"), collab.ControlledEpoch(t))
	return c.Dependencies.Notice("cancel", work)
}

func (c *Request) CancelCooperativeQueue(w model.Object) error {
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
