package task

import (
	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *request) Dispatch() (model.Object, error) {
	b := c.Body
	if !protocol.ValidID(b["worker_id"]) || !jsonx.Text(b["instruction"]) || !policy.CollabScope(b["scope"]) {
		return nil, model.Invalid
	}
	if !policy.Narrower(jsonx.Obj(b, "scope"), jsonx.Obj(c.Space, "scope")) {
		return nil, model.Forbidden
	}
	w, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(b, "worker_id"))
	if err != nil {
		return nil, err
	}
	if jsonx.Str(w, "space_id") != c.Params["space"] {
		return nil, model.Forbidden
	}
	if jsonx.Str(w, "state") != "attached" || !policy.DispatchableSpace(c.Space["state"]) {
		return nil, model.NotReady
	}
	key := policy.RandomCollabID()
	t := model.Object{"task_id": key, "space_id": c.Space["space_id"], "worker_id": b["worker_id"], "instruction": b["instruction"], "scope": b["scope"],
		"state": "accepted", "claim_id": "", "queued": true, "cancel_requested": false, "created_at": c.Now}
	title, err := c.Dependencies.SafeCollabName(jsonx.Str(b, "title"))
	if err != nil {
		return nil, err
	}
	if title != "" {
		t["title"] = title
	}
	t["membership_epoch"] = policy.ControlledEpoch(w)
	work := model.Object{"task": t}
	policy.BindWorkerInbox(work, jsonx.Str(w, "worker_id"), policy.ControlledEpoch(w))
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

func (c *request) Report() (model.Object, error) {
	b, t := c.Body, c.Task
	kind := jsonx.Str(b, "kind")
	coop := t["execution_mode"] == collab.Cooperative
	assignSeq := !jsonx.Has(b, "seq") && kind == "result" && !coop && c.Auth["attach_mode"] == "controlled"
	if (!assignSeq && !jsonx.Integer(1, 1<<62)(b["seq"])) || !jsonx.Enum("progress", "result", "blocked")(b["kind"]) ||
		((assignSeq || jsonx.Has(b, "evidence")) && jsonx.Obj(b, "evidence") == nil) || (jsonx.Has(b, "summary") && !jsonx.Text(b["summary"])) {
		return nil, model.Invalid
	}
	if jsonx.Str(c.Auth, "task_id") != c.Params["task"] || jsonx.Str(c.Auth, "claim_id") != jsonx.Str(t, "claim_id") {
		return nil, model.Forbidden
	}
	if coop != (c.Auth["attach_mode"] == collab.Cooperative) {
		return nil, model.Forbidden
	}
	if coop && (!jsonx.Shape(b, map[string]jsonx.Rule{"request_id": protocol.ValidID, "seq": jsonx.Integer(1, 1<<62), "kind": jsonx.Enum("progress", "blocked", "result")}, map[string]jsonx.Rule{"summary": jsonx.Text, "artifact_ids": jsonx.Array(protocol.ValidID), "evidence": func(v any) bool {
		return jsonx.Str(b, "kind") == "result" && c.validateSelfReport(jsonx.Obj(b, "evidence"))
	}}) || jsonx.Str(b, "kind") == "result" && !jsonx.Has(b, "evidence")) {
		return nil, model.Invalid
	}
	if jsonx.Has(b, "artifact_ids") {
		if !jsonx.Array(protocol.ValidID)(b["artifact_ids"]) {
			return nil, model.Invalid
		}
		for _, artifact := range jsonx.List(b, "artifact_ids") {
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
		if jsonx.Has(b, key) {
			data[key] = b[key]
		}
	}
	var seq int64
	if !assignSeq {
		seq = jsonx.Num(b, "seq")
	}
	var previous int64
	if err := dal.LastEventSequence(c.Tx, "task:"+c.Params["task"]).Scan(&previous); err != nil {
		return nil, err
	}
	if !assignSeq && seq <= previous {
		return c.Dependencies.Event("task:"+c.Params["task"], kind, c.Params["space"], seq, data)
	}
	if kind != "result" && !jsonx.Enum("running", "unknown")(t["state"]) {
		return nil, model.Conflict
	}
	evidence := jsonx.Obj(b, "evidence")
	if kind == "result" {
		if !jsonx.Enum("succeeded", "failed", "cancelled")(evidence["state"]) || (!coop && !policy.MatchingTurn(t, evidence)) {
			return nil, model.Conflict
		}
		var prior string
		err := dal.ResultEvent(c.Tx, "task:"+c.Params["task"]).Scan(&prior)
		if err == nil {
			if prior == string(protocol.JSONBytes(data)) {
				return model.Object{"last_seq": previous}, nil
			}
			return nil, model.ResultConflict
		}
		if !dal.IsMissing(err) {
			return nil, err
		}
		if coop {
			if policy.TaskTerminal(jsonx.Str(t, "state")) {
				return nil, model.Conflict
			}
			if err := c.finishCooperative(evidence); err != nil {
				return nil, err
			}
		}
		t["result_received"], t["result_at"] = true, c.Now
		if policy.TaskTerminal(jsonx.Str(t, "state")) && t["state"] != evidence["state"] {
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
		if err := c.settleTaskUnknown(); err != nil {
			return nil, err
		}
	}
	if coop && kind == "result" {
		if err := c.releaseTask(t); err != nil {
			return nil, err
		}
	}
	if kind == "result" && jsonx.Str(c.Space, "state") != "finished" {
		if _, err := c.Dependencies.Notice("result_available", model.Object{"task_id": c.Params["task"], "delivery_state": "queued"}); err != nil {
			return nil, err
		}
	}
	if !coop && kind == "blocked" && jsonx.Str(c.Space, "state") != "unknown" {
		if err := c.Dependencies.SaveSpace("waiting_user"); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *request) releaseTask(t model.Object) error {
	w, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(t, "worker_id"))
	if err != nil {
		return err
	}
	n, err := c.Dependencies.InFlight(jsonx.Str(w, "worker_id"))
	if err != nil {
		return err
	}
	if n == 0 && jsonx.Str(w, "state") == "detaching" {
		w["state"] = "detached"
		if err := dal.CollabSave(c.Tx, dal.Workers, jsonx.Str(w, "worker_id"), w); err != nil {
			return err
		}
	}
	if jsonx.Str(c.Space, "state") == "unknown" {
		return c.settleTaskUnknown()
	}
	return c.Dependencies.SettleSpace()
}

func (c *request) UploadArtifact() (model.Object, error) {
	task := c.Params["task"]
	if jsonx.Str(c.Auth, "task_id") != task || jsonx.Str(c.Auth, "claim_id") != jsonx.Str(c.Task, "claim_id") {
		return nil, model.Forbidden
	}
	var raw []byte
	err := dal.ArtifactMetadata(c.Tx, task, c.Params["artifact"]).Scan(&raw)
	if dal.IsMissing(err) {
		return nil, model.NotReady
	}
	if err != nil {
		return nil, err
	}
	meta, err := dal.CollabObject(raw)
	if err != nil {
		return nil, err
	}
	if jsonx.Num(meta, "size") != int64(len(c.ArtifactBytes)) || jsonx.Str(meta, "hash") != policy.CollabDigest(c.ArtifactBytes) {
		return nil, model.Conflict
	}
	_, err = dal.PublishCollabArtifact(c.Tx, c.ArtifactBytes, task, c.Params["artifact"])
	return nil, err
}

func (c *request) RegisterArtifact() (model.Object, error) {
	task := c.Params["task"]
	if jsonx.Str(c.Auth, "task_id") != task || jsonx.Str(c.Auth, "claim_id") != jsonx.Str(c.Task, "claim_id") {
		return nil, model.Forbidden
	}
	b := c.Body
	if !protocol.ValidID(b["artifact_id"]) || !protocol.ValidHash(b["hash"]) || !jsonx.Integer(0, model.MaxArtifact)(b["size"]) || !policy.ValidMediaType(b["type"]) {
		return nil, model.Invalid
	}
	meta := model.Object{"artifact_id": b["artifact_id"], "hash": b["hash"], "size": b["size"], "type": b["type"], "task_id": task}
	var raw string
	err := dal.ArtifactMetadata(c.Tx, task, b["artifact_id"]).Scan(&raw)
	if err == nil {
		if raw != string(protocol.JSONBytes(meta)) {
			return nil, model.Conflict
		}
		return meta, nil
	}
	if !dal.IsMissing(err) {
		return nil, err
	}
	var total, count int64
	if err := dal.ArtifactTotals(c.Tx, task).Scan(&total, &count); err != nil {
		return nil, err
	}
	if total+jsonx.Num(b, "size") > model.MaxTaskBytes || count >= 256 {
		return nil, model.TooLarge
	}
	_, err = dal.CreateCollabArtifact(c.Tx, task, b["artifact_id"], protocol.JSONBytes(meta))
	return meta, err
}

func (c *request) ReportCapabilities() (model.Object, error) {
	daemon := jsonx.Str(c.Auth, "daemon_id")
	caps := jsonx.Obj(c.Body, "capabilities")
	if !jsonx.Shape(caps, map[string]jsonx.Rule{"tools": jsonx.Array(policy.ReportedAgentType)}, map[string]jsonx.Rule{
		"ws_wakeup": jsonx.Boolean, "http_fallback": jsonx.Boolean, "bind_existing": jsonx.Boolean, "input_busy": jsonx.Boolean, "steer_supported": jsonx.Boolean,
		"exclusive_turn": jsonx.Boolean, "resume": jsonx.Boolean, "orphan_reconcile": jsonx.Boolean, "visible_spawn": jsonx.Boolean, "background_spawn": jsonx.Boolean,
		"host_mode": jsonx.Enum("real", "mock"),
	}) {
		return nil, model.Invalid
	}
	caps["tools"] = policy.RegisteredAgentTypes(caps)
	caps["ws_wakeup"], caps["http_fallback"] = caps["ws_wakeup"] == true, true
	if err := dal.CollabSave(c.Tx, dal.Daemons, daemon, caps); err != nil {
		return nil, err
	}
	caps["cooperative_attach_v1"] = true
	return caps, nil
}

// Claim replay preserves the original binding, but cannot grant a first start
// after the task has been cancelled.
func (c *request) CheckTaskClaimStart(cl model.Object) error {
	if _, err := dal.CollabGet(c.Tx, dal.Spaces, jsonx.Str(cl, "space_id")); err != nil {
		return err
	}
	if jsonx.Str(cl, "kind") != "task" || jsonx.Str(cl, "state") != "claimed" {
		return nil
	}
	task, err := dal.CollabGet(c.Tx, dal.Tasks, jsonx.Str(cl, "task_id"))
	if err != nil {
		return err
	}
	if task["cancel_requested"] == true && jsonx.Str(task, "turn_id") == "" {
		return model.TaskCancelPending
	}
	return nil
}

func (c *request) TaskClaimEvent(cl model.Object, kind string, e model.Object) error {
	key := jsonx.Str(cl, "task_id")
	t, err := dal.CollabGet(c.Tx, dal.Tasks, key)
	if err != nil {
		return err
	}
	if policy.TaskTerminal(jsonx.Str(t, "state")) {
		// Older records may have been completed by the summary alone.
		if kind == "stopped" && t["execution_stopped"] != true && policy.MatchingTurn(t, e) &&
			jsonx.Enum("succeeded", "failed", "cancelled")(e["state"]) {
			if t["state"] != e["state"] {
				t["result_conflict"] = true
			}
			t["state"], t["execution_stopped"] = e["state"], true
			t["finished_at"] = c.Now
			return dal.CollabSave(c.Tx, dal.Tasks, key, t)
		}
		return model.Conflict
	}
	if jsonx.Str(e, "task_id") != key || jsonx.Str(e, "claim_id") != jsonx.Str(cl, "claim_id") || jsonx.Str(e, "session_id") != jsonx.Str(t, "session_id") {
		return model.Forbidden
	}
	switch kind {
	case "failed":
		if e["not_started"] != true || jsonx.Has(e, "turn_id") || jsonx.Str(t, "turn_id") != "" ||
			!jsonx.Enum("claimed", "unknown")(cl["state"]) || !jsonx.Enum("accepted", "unknown")(t["state"]) {
			return model.Conflict
		}
		state := "failed"
		if t["cancel_requested"] == true {
			state = "cancelled"
			t["revoked_before_start"] = true
		}
		t["state"], cl["state"] = state, "completed"
	case "started":
		if jsonx.Str(t, "state") == "unknown" && jsonx.Str(cl, "state") == "unknown" && jsonx.Str(t, "turn_id") == "" && protocol.ValidID(e["turn_id"]) {
			// An initial start acknowledgement can arrive after the claim became uncertain.
			// Record its identity, then require reconciliation of current state.
			t["turn_id"], t["started_at"] = e["turn_id"], c.Now
			break
		}
		if jsonx.Str(t, "state") != "accepted" || !protocol.ValidID(e["turn_id"]) || jsonx.Str(cl, "state") != "claimed" {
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
		if kind == "reconcile" && e["state"] == "running" && jsonx.Str(e, "server_epoch") != c.Epoch {
			// Preserve sequence continuity when an old reconciliation is replayed
			// after the state epoch changes. The controller must obtain a current observation.
			if e["verified"] != true || !protocol.ValidID(e["turn_id"]) ||
				jsonx.Str(t, "turn_id") != "" && !policy.MatchingTurn(t, e) {
				return model.Conflict
			}
			return nil
		}
		if (kind == "reconcile" || kind == "stopped") && jsonx.Str(t, "state") == "unknown" && e["verified"] == true && jsonx.Str(t, "turn_id") == "" && protocol.ValidID(e["turn_id"]) {
			t["turn_id"] = e["turn_id"]
		}
		if !policy.MatchingTurn(t, e) && !(jsonx.Str(t, "turn_id") == "" && e["revoked_before_start"] == true && t["cancel_requested"] == true && e["state"] == "cancelled") {
			return model.Conflict
		}
		if kind == "reconcile" && jsonx.Str(t, "state") == "unknown" && e["state"] == "running" && e["verified"] == true {
			t["state"], cl["state"] = "running", "started"
			break
		}
		if !jsonx.Enum("succeeded", "failed", "cancelled")(e["state"]) {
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
			if jsonx.Obj(report, "evidence")["state"] != e["state"] {
				t["result_conflict"] = true
			}
		} else if !dal.IsMissing(err) {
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
	if policy.TaskTerminal(jsonx.Str(t, "state")) {
		t["finished_at"] = c.Now
	}
	if err := dal.CollabSave(c.Tx, dal.Tasks, key, t); err != nil {
		return err
	}
	if policy.TaskTerminal(jsonx.Str(t, "state")) {
		return c.releaseTask(t)
	}
	if kind == "reconcile" && jsonx.Str(c.Space, "state") == "unknown" {
		return c.settleTaskUnknown()
	}
	return nil
}

func (c *request) settleTaskUnknown() error {
	router, err := c.Dependencies.LatestRouterClaim(jsonx.Str(c.Space, "space_id"))
	if err != nil {
		return err
	}
	if jsonx.Enum("claimed", "started")(router["state"]) {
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
