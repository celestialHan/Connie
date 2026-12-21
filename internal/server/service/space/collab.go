package space

import (
	"slices"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *request) CreateSpace() (model.Object, error) {
	createdByUser := jsonx.Str(c.Auth, "role") == "user"
	var extra map[string]jsonx.Rule
	if !createdByUser {
		extra = map[string]jsonx.Rule{"scope": policy.CollabScope}
	}
	name, err := c.requestedProjectName(extra)
	if err != nil {
		return nil, err
	}
	owner, daemon, scope := jsonx.Str(c.Auth, "owner_id"), jsonx.Str(c.Auth, "daemon_id"), jsonx.Obj(c.Body, "scope")
	state := "awaiting_attach"
	if createdByUser {
		owner = jsonx.Str(c.Auth, "subject")
		binding, err := c.Dependencies.UserDaemonBinding(owner)
		if err != nil {
			return nil, err
		}
		daemon = jsonx.Str(binding, "daemon_id")
		grant := jsonx.Obj(binding, "scope")
		scope = model.Object{"directories": slices.Clone(jsonx.List(grant, "directories")), "actions": slices.Clone(jsonx.List(grant, "actions"))}
		state = "ready"
	} else {
		if !policy.CollabScope(c.Body["scope"]) {
			return nil, model.Invalid
		}
		if !policy.Narrower(scope, jsonx.Obj(c.Auth, "scope")) {
			return nil, model.Forbidden
		}
	}
	key := policy.RandomCollabID()
	value := model.Object{"space_id": key, "name": name, "scope": scope, "owner_id": owner,
		"daemon_id": daemon, "state": state, "initiator": c.Auth["subject"]}
	if err := dal.CollabSave(c.Tx, dal.Spaces, key, value); err != nil {
		return nil, err
	}
	if createdByUser {
		c.Space = value
		if _, err := c.Notice("wake", model.Object{"scope": scope}); err != nil {
			return nil, err
		}
	}
	// The welcome belongs to the conversation history and has no Daemon delivery target.
	intro := policy.RandomCollabID()
	if _, err := c.Dependencies.Event("router-intro:"+intro, "reply", key, 1, model.Object{
		"work_id": intro, "space_id": key, "kind": "reply", "router_intro": true, "created_at": c.Now,
		"text": "嗨，我是这个项目的协调员。你告诉我想做成什么，我来帮你拆任务、安排分工，跟进进度和结果。遇到需要你拍板的事，我会来问你。\n\n咱们先从哪件事开始？",
	}); err != nil {
		return nil, err
	}
	return value, nil
}

func (c *request) requestedProjectName(extra map[string]jsonx.Rule) (string, error) {
	if !jsonx.Shape(c.Body, map[string]jsonx.Rule{"request_id": protocol.ValidID, "name": jsonx.Text}, extra) {
		return "", model.Invalid
	}
	name, ok := protocol.NormalizeDisplayName(c.Body["name"])
	if !ok {
		return "", model.InvalidDisplayName
	}
	name, err := c.Dependencies.SafeCollabName(name)
	if err == nil && name == "" {
		return "", model.InvalidDisplayName
	}
	return name, err
}

func (c *request) userCreatedSpace() bool {
	owner := jsonx.Str(c.Space, "owner_id")
	return owner != "" && owner == jsonx.Str(c.Space, "initiator")
}

func (c *request) SaveSpace(state string) error {
	c.Space["state"] = state
	return dal.CollabSave(c.Tx, dal.Spaces, jsonx.Str(c.Space, "space_id"), c.Space)
}

func (c *request) ClaimWorkerTask() (model.Object, error) {
	if c.Auth["attach_mode"] != collab.Cooperative {
		return nil, model.Forbidden
	}
	w, err := c.Dependencies.Worker()
	if err != nil {
		return nil, err
	}
	return c.Dependencies.CooperativeClaim(w)
}

func (c *request) GetAgentSpace() (model.Object, error) {
	items, err := dal.CollabList(c.Tx, dal.Tasks, c.Params["space"])
	if jsonx.Str(c.Auth, "role") == "worker" {
		items = slices.DeleteFunc(items, func(t model.Object) bool {
			return jsonx.Str(t, "worker_id") != jsonx.Str(c.Auth, "subject") ||
				(t["execution_mode"] == collab.Cooperative && (c.Auth["attach_mode"] != collab.Cooperative || jsonx.Num(t, "membership_epoch") != jsonx.Num(c.Auth, "membership_epoch")))
		})
	}
	if err != nil {
		return nil, err
	}
	for _, task := range items {
		results, err := dal.TaskResults(c.Tx, "task:"+jsonx.Str(task, "task_id"))
		if err != nil {
			return nil, err
		}
		if len(results) > 0 {
			task["result"] = results[0]
		}
	}
	return model.Object{"space": c.Space, "tasks": items}, nil
}

func (c *request) ListAgentWorkers() (model.Object, error) {
	items, err := dal.VisibleWorkers(c.Tx, c.Params["space"])
	for _, item := range items {
		delete(item, "registration_name_hash")
		delete(item, "registration_hash")
		delete(item, "registration_grant")
	}
	return model.Object{"workers": items}, err
}

func (c *request) ListSpaceEvents() (model.Object, error) {
	items, err := dal.SpaceEvents(c.Tx, c.Params["space"], c.After, c.LogPageLimit())
	return model.Object{"items": items}, err
}

func (c *request) ListArtifacts() (model.Object, error) {
	items, err := c.Dependencies.SpaceArtifacts("")
	return model.Object{"artifacts": items}, err
}

func (c *request) RequestDecision() (model.Object, error) {
	if jsonx.Str(c.Space, "state") == "finished" {
		return nil, model.Conflict
	}
	if !jsonx.Text(c.Body["question"]) {
		return nil, model.Invalid
	}
	if !jsonx.Enum("ready", "running", "waiting_user")(c.Space["state"]) {
		return nil, model.Conflict
	}
	if err := c.SaveSpace("waiting_user"); err != nil {
		return nil, err
	}
	return c.Notice("decision", model.Object{"question": c.Body["question"]})
}

func (c *request) SteerTask() (model.Object, error) {
	return c.changeTask("steer", "instruction")
}

func (c *request) CancelTask() (model.Object, error) {
	return c.changeTask("cancel", "reason")
}

func (c *request) changeTask(kind, field string) (model.Object, error) {
	if jsonx.Str(c.Space, "state") == "finished" {
		return nil, model.Conflict
	}
	if policy.TaskTerminal(jsonx.Str(c.Task, "state")) {
		return nil, model.Conflict
	}
	if !jsonx.Text(c.Body[field]) {
		return nil, model.Invalid
	}
	if c.Task["execution_mode"] == collab.Cooperative {
		if kind == "steer" {
			return nil, collab.CapabilityUnavailable
		}
		return c.Dependencies.CancelCooperative(c.Task, c.Body[field])
	}
	if kind == "cancel" {
		c.Task["cancel_requested"] = true

		if err := dal.CollabSave(c.Tx, dal.Tasks, c.Params["task"], c.Task); err != nil {
			return nil, err
		}
	}
	work := model.Object{"task_id": c.Params["task"], field: c.Body[field]}
	policy.BindWorkerInbox(work, jsonx.Str(c.Task, "worker_id"), policy.ControlledEpoch(c.Task))
	work["delivery_state"] = "queued"
	if kind == "cancel" {
		work["worker_id"], work["target_role"] = c.Task["worker_id"], "worker"
	}
	return c.Notice(kind, work)
}

func (c *request) FinishProject() (model.Object, error) {
	if jsonx.Str(c.Space, "state") == "finished" {
		return nil, model.Conflict
	}

	key := c.Params["space"]
	if !jsonx.Text(c.Body["summary"]) {
		return nil, model.Invalid
	}
	n, err := c.Dependencies.Unsettled("")
	if err != nil {
		return nil, err
	}
	if n != 0 || jsonx.Str(c.Space, "state") == "unknown" {
		return nil, model.Conflict
	}
	claim, err := c.LatestRouterClaim(key)
	if err != nil {
		return nil, err
	}
	if claim == nil || claim["claim_id"] != c.Auth["claim_id"] {
		return nil, model.Forbidden
	}
	c.Space["summary"] = c.Body["summary"]
	if err := c.SaveSpace("finished"); err != nil {
		return nil, err
	}
	if _, err := dal.CompleteRouterWakeClaims(c.Tx, key); err != nil {
		return nil, err
	}
	// The CLI response can be lost. Commit the execution identity with the transition.
	_, err = c.Notice("project_finished", model.Object{
		"claim_id": claim["claim_id"], "session_id": claim["session_id"], "router_only": true,
	})
	return c.Space, err
}

func (c *request) SettleSpace() error {
	if c.userCreatedSpace() {
		return nil
	}
	space := jsonx.Str(c.Space, "space_id")
	n, err := c.Dependencies.InFlight("")
	if err != nil {
		return err
	}
	var attached int
	if err = dal.AttachedWorkerCount(c.Tx, space).Scan(&attached); err != nil {
		return err
	}
	if n == 0 && attached == 0 && jsonx.Enum("ready", "running", "waiting_user")(c.Space["state"]) {
		return c.SaveSpace("awaiting_attach")
	}
	return nil
}

func (c *request) Notice(kind string, data model.Object) (model.Object, error) {
	key := policy.RandomCollabID()
	data["work_id"], data["space_id"], data["daemon_id"], data["kind"], data["created_at"] = key, c.Space["space_id"], c.Space["daemon_id"], kind, c.Now
	if jsonx.Has(data, "delivery_state") && !jsonx.Has(data, "cooperative_worker_id") {
		data["delivery_id"] = key
	}
	if (jsonx.Has(data, "cooperative_worker_id") || jsonx.Has(data, "question_epoch")) && len(protocol.JSONBytes(data)) > collab.MaxCooperativeInboxItem {
		return nil, model.TooLarge
	}
	_, err := c.Dependencies.Event("notice:"+key, kind, jsonx.Str(c.Space, "space_id"), 1, data)
	return data, err
}

func (c *request) QueueIdleRouterWake() error {
	space := jsonx.Str(c.Space, "space_id")
	prior, err := c.LatestRouterClaim(space)
	if err != nil || prior != nil && prior["state"] != "completed" {
		return err
	}
	var pending bool
	if err := dal.HasRouterWake(c.Tx, space, jsonx.Str(prior, "claim_id")).Scan(&pending); err != nil || pending {
		return err
	}
	work := model.Object{"scope": c.Space["scope"]}
	if prior != nil {
		work["previous_claim_id"] = prior["claim_id"]
		if session := jsonx.Str(prior, "session_id"); session != "" {
			work["session_id"] = session
		}
	}
	_, err = c.Notice("wake", work)
	return err
}

func (c *request) LatestRouterClaim(spaceID string) (model.Object, error) {
	items, err := dal.LatestRouterClaim(c.Tx, spaceID)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return items[0], nil
}

func (c *request) RouterClaimEvent(cl model.Object, kind string, e model.Object) error {
	switch kind {
	case "started", "bound":
		if kind == "started" && jsonx.Str(cl, "state") == "unknown" && protocol.ValidID(e["session_id"]) &&
			(jsonx.Str(cl, "session_id") == "" || jsonx.Str(cl, "session_id") == jsonx.Str(e, "session_id")) {
			cl["session_id"] = e["session_id"]
			return nil
		}
		if !protocol.ValidID(e["session_id"]) || !jsonx.Enum("claimed", "started")(cl["state"]) || jsonx.Str(cl, "session_id") != "" && jsonx.Str(cl, "session_id") != jsonx.Str(e, "session_id") {
			return model.Conflict
		}
		cl["session_id"], cl["state"] = e["session_id"], "started"
	case "stopped":
		if e["verified"] != true || jsonx.Str(e, "claim_id") != jsonx.Str(cl, "claim_id") ||
			!protocol.ValidID(cl["session_id"]) || jsonx.Str(e, "session_id") != jsonx.Str(cl, "session_id") ||
			!jsonx.Enum("started", "unknown")(cl["state"]) {
			return model.Conflict
		}
		cl["state"] = "completed"
		if err := dal.CollabSave(c.Tx, dal.Claims, jsonx.Str(cl, "claim_id"), cl); err != nil {
			return err
		}
		return c.SettleRouter()
	case "unknown", "failed":
		if jsonx.Str(cl, "state") != "unknown" {
			cl["state"], cl["router_epoch"] = "unknown", policy.RouterEpoch(cl)+1
		}
		return c.SaveSpace("unknown")
	case "resumed", "reconcile":
		if kind == "resumed" && cl["rewake_required"] == true {
			return model.Conflict
		}
		savedSession := jsonx.Str(cl, "session_id")
		if !protocol.ValidID(e["session_id"]) || e["verified"] != true ||
			savedSession != "" && savedSession != jsonx.Str(e, "session_id") ||
			savedSession == "" && (kind != "reconcile" || jsonx.Str(e, "claim_id") != jsonx.Str(cl, "claim_id")) {
			return model.Conflict
		}
		if kind == "reconcile" && e["state"] == "running" {
			if cl["state"] != "unknown" || cl["rewake_required"] == true ||
				jsonx.Str(e, "claim_id") != jsonx.Str(cl, "claim_id") {
				return model.Conflict
			}
			if jsonx.Str(e, "server_epoch") != c.Epoch {
				return nil
			}
			latest, err := c.LatestRouterClaim(jsonx.Str(c.Space, "space_id"))
			if err != nil {
				return err
			}
			if jsonx.Str(latest, "claim_id") != jsonx.Str(cl, "claim_id") {
				return model.Conflict
			}
			var unknown, active int
			if err := dal.RouterSettlementCounts(c.Tx, c.Space["space_id"]).Scan(&unknown, &active); err != nil {
				return err
			}
			cl["state"], cl["session_id"] = "started", e["session_id"]
			if unknown != 0 {
				return c.SaveSpace("unknown")
			}
			if active > 0 {
				return c.SaveSpace("running")
			}
			return c.SettleRouter()
		}
		retire := kind == "reconcile" && cl["rewake_required"] == true && jsonx.Str(cl, "state") == "unknown"
		if !retire && !jsonx.Enum("waiting_user", "unknown")(c.Space["state"]) {
			return model.Conflict
		}
		if retire || kind == "reconcile" && jsonx.Str(c.Space, "state") == "unknown" {
			latest, err := c.LatestRouterClaim(jsonx.Str(c.Space, "space_id"))
			if err != nil {
				return err
			}
			if jsonx.Str(latest, "claim_id") != jsonx.Str(cl, "claim_id") {
				return model.Conflict
			}
			var unknown bool
			if err := dal.HasUnresolvedTasks(c.Tx, c.Space["space_id"]).Scan(&unknown); err != nil {
				return err
			}
			if unknown {
				return model.NotReady
			}
			cl["state"], cl["session_id"] = "completed", e["session_id"]
			return c.SettleRouter()
		}
		var unknown, active int
		err := dal.RouterSettlementCounts(c.Tx, c.Space["space_id"]).Scan(&unknown, &active)
		if err != nil {
			return err
		}
		if unknown != 0 {
			return model.NotReady
		}
		cl["state"], cl["session_id"] = "started", e["session_id"]
		state := "ready"
		if active > 0 {
			state = "running"
		}
		return c.SaveSpace(state)
	default:
		return model.Conflict
	}
	return nil
}

func (c *request) SettleRouter() error {
	var unknown, attached bool
	err := dal.SpaceSettlementCounts(c.Tx, c.Space["space_id"], c.Space["space_id"]).Scan(&unknown, &attached)
	if err != nil {
		return err
	}
	if unknown {
		return c.SaveSpace("unknown")
	}
	if attached {
		return c.SaveSpace("ready")
	}
	if active, err := c.Dependencies.InFlight(""); err != nil {
		return err
	} else if active > 0 {
		return c.SaveSpace("running")
	}
	if c.userCreatedSpace() {
		return c.SaveSpace("ready")
	}
	return c.SaveSpace("awaiting_attach")
}
