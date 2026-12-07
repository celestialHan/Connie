package task

import (
	"database/sql"
	"errors"
	"slices"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *Request) Dispatch() (model.Object, error) {
	b := c.Body
	if !wirejson.ID(b["worker_id"]) || !wirejson.Text(b["instruction"]) || !collab.CollabScope(b["scope"]) {
		return nil, model.Invalid
	}
	if !collab.Narrower(wirejson.Obj(b, "scope"), wirejson.Obj(c.Space, "scope")) {
		return nil, model.Forbidden
	}
	w, err := dal.CollabGet(c.Tx, dal.Workers, wirejson.Str(b, "worker_id"))
	if err != nil {
		return nil, err
	}
	if wirejson.Str(w, "space_id") != c.Params["space"] {
		return nil, model.Forbidden
	}
	if wirejson.Str(w, "state") != "attached" || !collab.DispatchableSpace(c.Space["state"]) {
		return nil, model.NotReady
	}
	key := collab.RandomCollabID()
	t := model.Object{"task_id": key, "space_id": c.Space["space_id"], "worker_id": b["worker_id"], "instruction": b["instruction"], "scope": b["scope"],
		"state": "accepted", "claim_id": "", "queued": true, "cancel_requested": false, "created_at": c.Now}
	title, err := c.Dependencies.SafeCollabName(wirejson.Str(b, "title"))
	if err != nil {
		return nil, err
	}
	if title != "" {
		t["title"] = title
	}
	t["membership_epoch"] = collab.ControlledEpoch(w)
	work := model.Object{"task": t}
	collab.BindWorkerInbox(work, wirejson.Str(w, "worker_id"), collab.ControlledEpoch(w))
	out := model.Object{"task_id": key, "state": "accepted"}
	if w["attach_mode"] == collab.Cooperative {
		t["execution_mode"] = collab.Cooperative
		work["cooperative_worker_id"], work["membership_epoch"] = w["worker_id"], w["membership_epoch"]
		out["delivery_state"] = "waiting_for_claim"
	}
	if err := dal.CollabSave(c.Tx, dal.Tasks, key, t); err != nil {
		return nil, err
	}
	_, err = c.Dependencies.Notice("task", work)
	return out, err
}

func (c *Request) Report() (model.Object, error) {
	b, t := c.Body, c.Task
	kind := wirejson.Str(b, "kind")
	coop := t["execution_mode"] == collab.Cooperative
	assignSeq := !wirejson.Has(b, "seq") && kind == "result" && !coop && c.Auth["attach_mode"] == "controlled"
	if (!assignSeq && !wirejson.Integer(1, 1<<62)(b["seq"])) || !wirejson.Enum("progress", "result", "blocked")(b["kind"]) ||
		((assignSeq || wirejson.Has(b, "evidence")) && wirejson.Obj(b, "evidence") == nil) || (wirejson.Has(b, "summary") && !wirejson.Text(b["summary"])) {
		return nil, model.Invalid
	}
	if wirejson.Str(c.Auth, "task_id") != c.Params["task"] || wirejson.Str(c.Auth, "claim_id") != wirejson.Str(t, "claim_id") {
		return nil, model.Forbidden
	}
	if coop != (c.Auth["attach_mode"] == collab.Cooperative) {
		return nil, model.Forbidden
	}
	if coop && (!wirejson.Shape(b, map[string]wirejson.Rule{"request_id": wirejson.ID, "seq": wirejson.Integer(1, 1<<62), "kind": wirejson.Enum("progress", "blocked", "result")}, map[string]wirejson.Rule{"summary": wirejson.Text, "artifact_ids": wirejson.Array(wirejson.ID), "evidence": func(v any) bool {
		return wirejson.Str(b, "kind") == "result" && c.ValidateSelfReport(wirejson.Obj(b, "evidence"))
	}}) || wirejson.Str(b, "kind") == "result" && !wirejson.Has(b, "evidence")) {
		return nil, model.Invalid
	}
	if wirejson.Has(b, "artifact_ids") {
		if !wirejson.Array(wirejson.ID)(b["artifact_ids"]) {
			return nil, model.Invalid
		}
		for _, artifact := range wirejson.List(b, "artifact_ids") {
			var published bool
			err := dal.ArtifactPublished(c.Tx, c.Params["task"], artifact).Scan(&published)
			if err != nil {
				return nil, err
			}
			if !published {
				return nil, model.NotReady
			}
		}
	}
	data := model.Object{}
	for _, key := range []string{"kind", "evidence", "summary", "artifact_ids"} {
		if wirejson.Has(b, key) {
			data[key] = b[key]
		}
	}
	var seq int64
	if !assignSeq {
		seq = wirejson.Num(b, "seq")
	}
	var previous int64
	if err := dal.LastEventSequence(c.Tx, "task:"+c.Params["task"]).Scan(&previous); err != nil {
		return nil, err
	}
	if !assignSeq && seq <= previous {
		return c.Dependencies.Event("task:"+c.Params["task"], kind, c.Params["space"], seq, data)
	}
	if kind != "result" && !wirejson.Enum("running", "unknown")(t["state"]) {
		return nil, model.Conflict
	}
	evidence := wirejson.Obj(b, "evidence")
	if kind == "result" {
		if !wirejson.Enum("succeeded", "failed", "cancelled")(evidence["state"]) || (!coop && !collab.MatchingTurn(t, evidence)) {
			return nil, model.Conflict
		}
		var prior string
		err := dal.ResultEvent(c.Tx, "task:"+c.Params["task"]).Scan(&prior)
		if err == nil {
			if prior == string(wirejson.JSONBytes(data)) {
				return model.Object{"last_seq": previous}, nil
			}
			return nil, model.ResultConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if coop {
			if collab.TaskTerminal(wirejson.Str(t, "state")) {
				return nil, model.Conflict
			}
			if err := c.FinishCooperative(evidence); err != nil {
				return nil, err
			}
		}
		t["result_received"], t["result_at"] = true, c.Now
		if collab.TaskTerminal(wirejson.Str(t, "state")) && t["state"] != evidence["state"] {
			t["result_conflict"] = true
		}
		if err := dal.CollabSave(c.Tx, dal.Tasks, c.Params["task"], t); err != nil {
			return nil, err
		}
	}
	out, err := c.Dependencies.Event("task:"+c.Params["task"], kind, c.Params["space"], seq, data)
	if err != nil {
		return nil, err
	}
	if coop && kind == "progress" && t["state"] == "unknown" {
		t["state"] = "running"
		if err := dal.CollabSave(c.Tx, dal.Tasks, c.Params["task"], t); err != nil {
			return nil, err
		}
		if err := c.SettleTaskUnknown(); err != nil {
			return nil, err
		}
	}
	if coop && kind == "result" {
		if err := c.ReleaseTask(t); err != nil {
			return nil, err
		}
	}
	if kind == "result" && wirejson.Str(c.Space, "state") != "finished" {
		if _, err := c.Dependencies.Notice("result_available", model.Object{"task_id": c.Params["task"], "delivery_state": "queued"}); err != nil {
			return nil, err
		}
	}
	if !coop && kind == "blocked" && wirejson.Str(c.Space, "state") != "unknown" {
		if err := c.Dependencies.SaveSpace("waiting_user"); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *Request) ReleaseTask(t model.Object) error {
	w, err := dal.CollabGet(c.Tx, dal.Workers, wirejson.Str(t, "worker_id"))
	if err != nil {
		return err
	}
	n, err := c.Dependencies.InFlight(wirejson.Str(w, "worker_id"))
	if err != nil {
		return err
	}
	if n == 0 && wirejson.Str(w, "state") == "detaching" {
		w["state"] = "detached"
		if err := dal.CollabSave(c.Tx, dal.Workers, wirejson.Str(w, "worker_id"), w); err != nil {
			return err
		}
	}
	if wirejson.Str(c.Space, "state") == "unknown" {
		return c.SettleTaskUnknown()
	}
	if err := c.Dependencies.SettleSpace(); err != nil {
		return err
	}
	if t["execution_mode"] != collab.Cooperative {
		c.MarkQueuedTasks(wirejson.Str(w, "worker_id"))
	}
	return nil
}

func (c *Request) Artifact() (model.Object, error) {
	task := c.Params["task"]
	if wirejson.Str(c.Auth, "task_id") != task || wirejson.Str(c.Auth, "claim_id") != wirejson.Str(c.Task, "claim_id") {
		return nil, model.Forbidden
	}
	if c.Route.Method == "PUT" {
		var raw []byte
		err := dal.ArtifactMetadata(c.Tx, task, c.Params["artifact"]).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, model.NotReady
		}
		if err != nil {
			return nil, err
		}
		meta, err := dal.CollabObject(raw)
		if err != nil {
			return nil, err
		}
		if wirejson.Num(meta, "size") != int64(len(c.ArtifactBytes)) || wirejson.Str(meta, "hash") != collab.CollabDigest(c.ArtifactBytes) {
			return nil, model.Conflict
		}
		_, err = dal.PublishCollabArtifact(c.Tx, c.ArtifactBytes, task, c.Params["artifact"])
		return nil, err
	}
	b := c.Body
	if !wirejson.ID(b["artifact_id"]) || !wirejson.Hash(b["hash"]) || !wirejson.Integer(0, model.MaxArtifact)(b["size"]) || !collab.ValidMediaType(b["type"]) {
		return nil, model.Invalid
	}
	meta := model.Object{"artifact_id": b["artifact_id"], "hash": b["hash"], "size": b["size"], "type": b["type"], "task_id": task}
	var raw string
	err := dal.ArtifactMetadata(c.Tx, task, b["artifact_id"]).Scan(&raw)
	if err == nil {
		if raw != string(wirejson.JSONBytes(meta)) {
			return nil, model.Conflict
		}
		return meta, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var total, count int64
	if err := dal.ArtifactTotals(c.Tx, task).Scan(&total, &count); err != nil {
		return nil, err
	}
	if total+wirejson.Num(b, "size") > model.MaxTaskBytes || count >= 256 {
		return nil, model.TooLarge
	}
	_, err = dal.CreateCollabArtifact(c.Tx, task, b["artifact_id"], wirejson.JSONBytes(meta))
	return meta, err
}

func (c *Request) Control() (model.Object, error) {
	daemon := wirejson.Str(c.Auth, "daemon_id")
	switch c.Route.Path {
	case "daemons/:daemon/capabilities":
		caps := wirejson.Obj(c.Body, "capabilities")
		if !wirejson.Shape(caps, map[string]wirejson.Rule{"tools": wirejson.Array(wirejson.Enum("codex", "claude_code"))}, map[string]wirejson.Rule{
			"ws_wakeup": wirejson.Boolean, "http_fallback": wirejson.Boolean, "bind_existing": wirejson.Boolean, "input_busy": wirejson.Boolean, "steer_supported": wirejson.Boolean,
			"exclusive_turn": wirejson.Boolean, "resume": wirejson.Boolean, "orphan_reconcile": wirejson.Boolean, "visible_spawn": wirejson.Boolean, "background_spawn": wirejson.Boolean,
			"host_mode": wirejson.Enum("real", "mock"),
		}) {
			return nil, model.Invalid
		}
		tools := wirejson.List(caps, "tools")
		caps["tools"] = []string{}
		if slices.Contains(tools, "codex") {
			caps["tools"] = []string{"codex"}
		}
		enabled := c.WakeupEnabled && caps["ws_wakeup"] == true
		caps["ws_wakeup"], caps["http_fallback"] = enabled, true
		if err := dal.CollabSave(c.Tx, dal.Daemons, daemon, caps); err != nil {
			return nil, err
		}
		c.WakeupDeclaration = &enabled
		caps["cooperative_attach_v1"] = true
		return caps, nil
	case "daemons/:daemon/receipts":
		return c.Dependencies.DeliveryReceipt()
	case "daemons/:daemon/work":
		return c.Dependencies.Work()
	case "claims":
		return c.Dependencies.Claim()
	case "claims/:claim/events":
		return c.Dependencies.ClaimEvent()
	}
	return nil, model.NotFound
}

// Claim replay preserves the original binding, but cannot grant a first start
// after the task has been cancelled.
func (c *Request) CheckTaskClaimStart(cl model.Object) error {
	if _, err := dal.CollabGet(c.Tx, dal.Spaces, wirejson.Str(cl, "space_id")); err != nil {
		return err
	}
	if wirejson.Str(cl, "kind") != "task" || wirejson.Str(cl, "state") != "claimed" {
		return nil
	}
	task, err := dal.CollabGet(c.Tx, dal.Tasks, wirejson.Str(cl, "task_id"))
	if err != nil {
		return err
	}
	if task["cancel_requested"] == true && wirejson.Str(task, "turn_id") == "" {
		return model.TaskCancelPending
	}
	return nil
}

func (c *Request) TaskClaimEvent(cl model.Object, kind string, e model.Object) error {
	key := wirejson.Str(cl, "task_id")
	t, err := dal.CollabGet(c.Tx, dal.Tasks, key)
	if err != nil {
		return err
	}
	if collab.TaskTerminal(wirejson.Str(t, "state")) {
		// Older records may have been completed by the summary alone.
		if kind == "stopped" && t["execution_stopped"] != true && collab.MatchingTurn(t, e) &&
			wirejson.Enum("succeeded", "failed", "cancelled")(e["state"]) {
			if t["state"] != e["state"] {
				t["result_conflict"] = true
			}
			t["state"], t["execution_stopped"] = e["state"], true
			t["finished_at"] = c.Now
			return dal.CollabSave(c.Tx, dal.Tasks, key, t)
		}
		return model.Conflict
	}
	if wirejson.Str(e, "task_id") != key || wirejson.Str(e, "claim_id") != wirejson.Str(cl, "claim_id") || wirejson.Str(e, "session_id") != wirejson.Str(t, "session_id") {
		return model.Forbidden
	}
	switch kind {
	case "failed":
		if e["not_started"] != true || wirejson.Has(e, "turn_id") || wirejson.Str(t, "turn_id") != "" ||
			!wirejson.Enum("claimed", "unknown")(cl["state"]) || !wirejson.Enum("accepted", "unknown")(t["state"]) {
			return model.Conflict
		}
		state := "failed"
		if t["cancel_requested"] == true {
			state = "cancelled"
			t["revoked_before_start"] = true
		}
		t["state"], cl["state"] = state, "completed"
	case "started":
		if wirejson.Str(t, "state") == "unknown" && wirejson.Str(cl, "state") == "unknown" && wirejson.Str(t, "turn_id") == "" && wirejson.ID(e["turn_id"]) {
			// An initial start acknowledgement can arrive after a restart.
			// Record its identity, then require reconciliation of current state.
			t["turn_id"], t["started_at"] = e["turn_id"], c.Now
			break
		}
		if wirejson.Str(t, "state") != "accepted" || !wirejson.ID(e["turn_id"]) || wirejson.Str(cl, "state") != "claimed" {
			return model.Conflict
		}
		t["turn_id"], t["state"], cl["state"] = e["turn_id"], "running", "started"
		t["started_at"] = c.Now
	case "unknown":
		t["state"], cl["state"] = "unknown", "unknown"
		if err := c.Dependencies.SaveSpace("unknown"); err != nil {
			return err
		}
	case "stopped", "reconcile":
		if kind == "reconcile" && e["state"] == "running" && wirejson.Str(e, "server_epoch") != c.Epoch {
			// Preserve sequence continuity when an old reconciliation is replayed
			// after another boot. The controller must obtain a current observation.
			if e["verified"] != true || !wirejson.ID(e["turn_id"]) ||
				wirejson.Str(t, "turn_id") != "" && !collab.MatchingTurn(t, e) {
				return model.Conflict
			}
			return nil
		}
		if (kind == "reconcile" || kind == "stopped") && wirejson.Str(t, "state") == "unknown" && e["verified"] == true && wirejson.Str(t, "turn_id") == "" && wirejson.ID(e["turn_id"]) {
			t["turn_id"] = e["turn_id"]
		}
		if !collab.MatchingTurn(t, e) && !(wirejson.Str(t, "turn_id") == "" && e["revoked_before_start"] == true && t["cancel_requested"] == true && e["state"] == "cancelled") {
			return model.Conflict
		}
		if kind == "reconcile" && wirejson.Str(t, "state") == "unknown" && e["state"] == "running" && e["verified"] == true {
			t["state"], cl["state"] = "running", "started"
			break
		}
		if !wirejson.Enum("succeeded", "failed", "cancelled")(e["state"]) {
			return model.Conflict
		}
		var raw string
		err := dal.ResultEvent(c.Tx, "task:"+key).Scan(&raw)
		if err == nil {
			report, err := dal.CollabObject([]byte(raw))
			if err != nil {
				return err
			}
			t["result_received"] = true
			if wirejson.Obj(report, "evidence")["state"] != e["state"] {
				t["result_conflict"] = true
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		t["state"], cl["state"], t["execution_stopped"] = e["state"], "completed", true
	case "cancel_ack":
		if t["cancel_requested"] != true {
			return model.Conflict
		}
	default:
		return model.Conflict
	}
	if collab.TaskTerminal(wirejson.Str(t, "state")) {
		t["finished_at"] = c.Now
	}
	if err := dal.CollabSave(c.Tx, dal.Tasks, key, t); err != nil {
		return err
	}
	if collab.TaskTerminal(wirejson.Str(t, "state")) {
		return c.ReleaseTask(t)
	}
	if kind == "reconcile" && wirejson.Str(c.Space, "state") == "unknown" {
		return c.SettleTaskUnknown()
	}
	return nil
}

func (c *Request) SettleTaskUnknown() error {
	router, err := c.Dependencies.LatestRouterClaim(wirejson.Str(c.Space, "space_id"))
	if err != nil {
		return err
	}
	if wirejson.Enum("claimed", "started")(router["state"]) {
		var unknown, active int
		if err := dal.RouterSettlementCounts(c.Tx, c.Space["space_id"]).Scan(&unknown, &active); err != nil || unknown != 0 {
			return err
		}
		if active != 0 {
			return c.Dependencies.SaveSpace("running")
		}
		return c.Dependencies.SettleRouter()
	}
	if router["state"] == "completed" || router["rewake_required"] == true {
		return c.Dependencies.SettleRouter()
	}
	return nil
}
