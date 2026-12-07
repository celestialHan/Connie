package space

import (
	"slices"
	"strings"

	"connie/internal/pkg/textnorm"
	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *Request) CreateSpace() (model.Object, error) {
	createdByUser := wirejson.Str(c.Auth, "role") == "user"
	var extra map[string]wirejson.Rule
	if !createdByUser {
		extra = map[string]wirejson.Rule{"scope": collab.CollabScope}
	}
	name, err := c.requestedProjectName(extra)
	if err != nil {
		return nil, err
	}
	owner, daemon, scope := wirejson.Str(c.Auth, "owner_id"), wirejson.Str(c.Auth, "daemon_id"), wirejson.Obj(c.Body, "scope")
	state := "awaiting_attach"
	if createdByUser {
		owner = wirejson.Str(c.Auth, "subject")
		binding, err := c.Dependencies.UserDaemonBinding(owner)
		if err != nil {
			return nil, err
		}
		daemon = wirejson.Str(binding, "daemon_id")
		grant := wirejson.Obj(binding, "scope")
		scope = model.Object{"directories": slices.Clone(wirejson.List(grant, "directories")), "actions": slices.Clone(wirejson.List(grant, "actions"))}
		state = "ready"
	} else {
		if !collab.CollabScope(c.Body["scope"]) {
			return nil, model.Invalid
		}
		if !collab.Narrower(scope, wirejson.Obj(c.Auth, "scope")) {
			return nil, model.Forbidden
		}
	}
	key := collab.RandomCollabID()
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
	intro := collab.RandomCollabID()
	if _, err := c.Dependencies.Event("router-intro:"+intro, "reply", key, 1, model.Object{
		"work_id": intro, "space_id": key, "kind": "reply", "router_intro": true, "created_at": c.Now,
		"text": "嗨，我是这个项目的协调员。你告诉我想做成什么，我来帮你拆任务、安排分工，跟进进度和结果。遇到需要你拍板的事，我会来问你。\n\n咱们先从哪件事开始？",
	}); err != nil {
		return nil, err
	}
	return value, nil
}

func (c *Request) requestedProjectName(extra map[string]wirejson.Rule) (string, error) {
	if !wirejson.Shape(c.Body, map[string]wirejson.Rule{"request_id": wirejson.ID, "name": wirejson.Text}, extra) {
		return "", model.Invalid
	}
	name, ok := textnorm.NormalizeDisplayName(c.Body["name"])
	if !ok {
		return "", model.InvalidDisplayName
	}
	name, err := c.Dependencies.SafeCollabName(name)
	if err == nil && name == "" {
		return "", model.InvalidDisplayName
	}
	return name, err
}

func (c *Request) UserCreatedSpace() bool {
	owner := wirejson.Str(c.Space, "owner_id")
	return owner != "" && owner == wirejson.Str(c.Space, "initiator")
}

func (c *Request) SaveSpace(state string) error {
	prior := wirejson.Str(c.Space, "state")
	c.Space["state"] = state
	if err := dal.CollabSave(c.Tx, dal.Spaces, wirejson.Str(c.Space, "space_id"), c.Space); err != nil {
		return err
	}
	taskClaimable := wirejson.Enum("ready", "running")
	if !taskClaimable(prior) && taskClaimable(state) {
		c.MarkQueuedTasks("")
	}
	active := wirejson.Enum("running", "waiting_user", "unknown")
	if c.WakeupEnabled && (prior != "ready" && state == "ready" || active(prior) && !active(state)) {
		daemon := wirejson.Str(c.Space, "daemon_id")
		var pending bool
		if err := dal.HasReadyRouterWake(c.Tx, daemon).Scan(&pending); err == nil && pending {
			c.MarkWorkAvailable(daemon)
		}
	}
	return nil
}

func (c *Request) SpaceOperation() (model.Object, error) {
	key := c.Params["space"]
	switch c.Route.Path {
	case "spaces/:space/cooperative-registrations":
		return c.Dependencies.CooperativeRegistration()
	case model.CooperativeMembershipRoute, "spaces/:space/tasks/:task/cooperative-prepare":
		return c.Dependencies.CooperativePrepare()
	case model.WorkerInboxRoute, model.WorkerInboxItemRoute, model.WorkerInboxAckRoute,
		model.RouterInboxRoute, model.RouterInboxItemRoute, model.RouterInboxAckRoute:
		return c.Inbox()
	case model.WorkerMessageRoute:
		return c.SendWorkerMessage()
	case model.WorkerCommandApprovalRoute:
		return c.NoticeWorkerCommandApproval()
	case "spaces/:space/workers/:worker/claims":
		if c.Auth["attach_mode"] != collab.Cooperative {
			return nil, model.Forbidden
		}
		w, err := c.Dependencies.Worker()
		if err != nil {
			return nil, err
		}
		return c.Dependencies.CooperativeClaim(w)
	case "spaces/:space":
		items, err := dal.CollabList(c.Tx, dal.Tasks, key)
		if wirejson.Str(c.Auth, "role") == "worker" {
			items = slices.DeleteFunc(items, func(t model.Object) bool {
				return wirejson.Str(t, "worker_id") != wirejson.Str(c.Auth, "subject") ||
					(t["execution_mode"] == collab.Cooperative && (c.Auth["attach_mode"] != collab.Cooperative || wirejson.Num(t, "membership_epoch") != wirejson.Num(c.Auth, "membership_epoch")))
			})
		}
		if err != nil {
			return nil, err
		}
		for _, task := range items {
			results, err := dal.TaskResults(c.Tx, "task:"+wirejson.Str(task, "task_id"))
			if err != nil {
				return nil, err
			}
			if len(results) > 0 {
				task["result"] = results[0]
			}
		}
		return model.Object{"space": c.Space, "tasks": items}, nil
	case "spaces/:space/workers":
		items, err := dal.VisibleWorkers(c.Tx, key)
		for _, item := range items {
			delete(item, "registration_name_hash")
			delete(item, "registration_hash")
			delete(item, "registration_grant")
		}
		return model.Object{"workers": items}, err
	case "spaces/:space/log":
		items, err := dal.SpaceEvents(c.Tx, key, c.After, c.LogPageLimit())
		return model.Object{"items": items}, err
	case "spaces/:space/artifacts":
		items, err := c.Dependencies.SpaceArtifacts("")
		return model.Object{"artifacts": items}, err
	case "spaces/:space/attachments":
		return c.Dependencies.Attach()
	case "spaces/:space/workers/:worker/detach":
		return c.Dependencies.Detach()
	case "spaces/:space/wake":
		return c.Wake()
	case "spaces/:space/tasks":
		return c.Dependencies.Dispatch()
	case "spaces/:space/tasks/:task/reports":
		return c.Dependencies.Report()
	case model.RouterReplyRoute:
		return c.RouterReply()
	case "spaces/:space/tasks/:task/artifacts", "spaces/:space/tasks/:task/artifacts/:artifact":
		return c.Dependencies.Artifact()
	}
	if wirejson.Str(c.Space, "state") == "finished" {
		return nil, model.Conflict
	}
	switch c.Route.Path {
	case "spaces/:space/finish":
		if !wirejson.Text(c.Body["summary"]) {
			return nil, model.Invalid
		}
		n, err := c.Dependencies.Unsettled("")
		if err != nil {
			return nil, err
		}
		if n != 0 || wirejson.Str(c.Space, "state") == "unknown" {
			return nil, model.Conflict
		}
		c.Space["summary"] = c.Body["summary"]
		if err := c.SaveSpace("finished"); err != nil {
			return nil, err
		}
		_, err = dal.CompleteRouterWakeClaims(c.Tx, key)
		return c.Space, err
	case "spaces/:space/questions":
		if !wirejson.Text(c.Body["text"]) {
			return nil, model.Invalid
		}
		w, err := c.Dependencies.Worker()
		if err != nil {
			return nil, err
		}
		if w["state"] != "attached" && !(w["attach_mode"] == collab.Cooperative && w["state"] == "detaching") {
			return nil, model.NotReady
		}
		data := model.Object{"text": c.Body["text"], "worker_id": w["worker_id"],
			"question_epoch": collab.ControlledEpoch(w), "attach_mode": w["attach_mode"], "delivery_state": "queued"}
		return c.Notice("question", data)
	case "spaces/:space/decisions":
		if !wirejson.Text(c.Body["question"]) {
			return nil, model.Invalid
		}
		if !wirejson.Enum("ready", "running", "waiting_user")(c.Space["state"]) {
			return nil, model.Conflict
		}
		if err := c.SaveSpace("waiting_user"); err != nil {
			return nil, err
		}
		return c.Notice("decision", model.Object{"question": c.Body["question"]})
	case "spaces/:space/tasks/:task/steer", "spaces/:space/tasks/:task/cancel":
		if collab.TaskTerminal(wirejson.Str(c.Task, "state")) {
			return nil, model.Conflict
		}
		kind, field := "steer", "instruction"
		if strings.HasSuffix(c.Route.Path, "/cancel") {
			kind, field = "cancel", "reason"
		}
		if !wirejson.Text(c.Body[field]) {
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
		collab.BindWorkerInbox(work, wirejson.Str(c.Task, "worker_id"), collab.ControlledEpoch(c.Task))
		work["delivery_state"] = "queued"
		if kind == "cancel" {
			work["worker_id"], work["target_role"] = c.Task["worker_id"], "worker"
		}
		return c.Notice(kind, work)
	}
	return nil, model.NotFound
}

func (c *Request) SettleSpace() error {
	if c.UserCreatedSpace() {
		return nil
	}
	space := wirejson.Str(c.Space, "space_id")
	n, err := c.Dependencies.InFlight("")
	if err != nil {
		return err
	}
	var attached int
	if err = dal.AttachedWorkerCount(c.Tx, space).Scan(&attached); err != nil {
		return err
	}
	if n == 0 && attached == 0 && wirejson.Enum("ready", "running", "waiting_user")(c.Space["state"]) {
		return c.SaveSpace("awaiting_attach")
	}
	return nil
}

func (c *Request) Notice(kind string, data model.Object) (model.Object, error) {
	key := collab.RandomCollabID()
	data["work_id"], data["space_id"], data["daemon_id"], data["kind"], data["created_at"] = key, c.Space["space_id"], c.Space["daemon_id"], kind, c.Now
	if wirejson.Has(data, "delivery_state") && !wirejson.Has(data, "cooperative_worker_id") {
		data["delivery_id"] = key
	}
	if (wirejson.Has(data, "cooperative_worker_id") || wirejson.Has(data, "question_epoch")) && len(wirejson.JSONBytes(data)) > collab.MaxCooperativeInboxItem {
		return nil, model.TooLarge
	}
	_, err := c.Dependencies.Event("notice:"+key, kind, wirejson.Str(c.Space, "space_id"), 1, data)
	return data, err
}

func (c *Request) Wake() (model.Object, error) {
	w, err := c.Dependencies.Worker()
	if err == model.Forbidden && c.Dependencies.Initiator() {
		return nil, model.NotReady
	}
	if err != nil {
		return nil, err
	}
	if !c.Dependencies.Initiator() {
		return nil, model.Forbidden
	}
	if wirejson.Str(w, "state") != "attached" || !wirejson.Enum("ready", "running")(c.Space["state"]) {
		return nil, model.NotReady
	}
	prior, err := c.LatestRouterClaim(wirejson.Str(c.Space, "space_id"))
	if err != nil {
		return nil, err
	}
	return c.Notice("wake", c.RouterWakeWork(prior))
}

func (c *Request) RouterWakeWork(prior model.Object) model.Object {
	work := model.Object{"scope": c.Space["scope"]}
	if prior != nil {
		work["previous_claim_id"] = prior["claim_id"]
		if session := wirejson.Str(prior, "session_id"); session != "" {
			work["session_id"] = session
		}
		if wirejson.Str(prior, "state") != "completed" {
			work["notification_only"] = true
		}
	}
	return work
}

func (c *Request) QueueIdleRouterWake() error {
	space := wirejson.Str(c.Space, "space_id")
	prior, err := c.LatestRouterClaim(space)
	if err != nil || prior != nil && prior["state"] != "completed" {
		return err
	}
	var pending bool
	if err := dal.HasRouterWake(c.Tx, space, wirejson.Str(prior, "claim_id")).Scan(&pending); err != nil || pending {
		return err
	}
	_, err = c.Notice("wake", c.RouterWakeWork(prior))
	return err
}

func (c *Request) LatestRouterClaim(spaceID string) (model.Object, error) {
	items, err := dal.LatestRouterClaim(c.Tx, spaceID)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return items[0], nil
}

func (c *Request) RouterClaimEvent(cl model.Object, kind string, e model.Object) error {
	switch kind {
	case "started", "bound":
		if kind == "started" && wirejson.Str(cl, "state") == "unknown" && wirejson.ID(e["session_id"]) &&
			(wirejson.Str(cl, "session_id") == "" || wirejson.Str(cl, "session_id") == wirejson.Str(e, "session_id")) {
			cl["session_id"] = e["session_id"]
			return nil
		}
		if !wirejson.ID(e["session_id"]) || !wirejson.Enum("claimed", "started")(cl["state"]) || wirejson.Str(cl, "session_id") != "" && wirejson.Str(cl, "session_id") != wirejson.Str(e, "session_id") {
			return model.Conflict
		}
		cl["session_id"], cl["state"] = e["session_id"], "started"
	case "stopped":
		if e["verified"] != true || wirejson.Str(e, "claim_id") != wirejson.Str(cl, "claim_id") ||
			!wirejson.ID(cl["session_id"]) || wirejson.Str(e, "session_id") != wirejson.Str(cl, "session_id") ||
			!wirejson.Enum("started", "unknown")(cl["state"]) {
			return model.Conflict
		}
		cl["state"] = "completed"
		if err := dal.CollabSave(c.Tx, dal.Claims, wirejson.Str(cl, "claim_id"), cl); err != nil {
			return err
		}
		return c.SettleRouter()
	case "unknown", "failed":
		if wirejson.Str(cl, "state") != "unknown" {
			cl["state"], cl["router_epoch"] = "unknown", collab.RouterEpoch(cl)+1
		}
		return c.SaveSpace("unknown")
	case "resumed", "reconcile":
		if kind == "resumed" && cl["rewake_required"] == true {
			return model.Conflict
		}
		savedSession := wirejson.Str(cl, "session_id")
		if !wirejson.ID(e["session_id"]) || e["verified"] != true ||
			savedSession != "" && savedSession != wirejson.Str(e, "session_id") ||
			savedSession == "" && (kind != "reconcile" || wirejson.Str(e, "claim_id") != wirejson.Str(cl, "claim_id")) {
			return model.Conflict
		}
		if kind == "reconcile" && e["state"] == "running" {
			if cl["state"] != "unknown" || cl["rewake_required"] == true ||
				wirejson.Str(e, "claim_id") != wirejson.Str(cl, "claim_id") {
				return model.Conflict
			}
			if wirejson.Str(e, "server_epoch") != c.Epoch {
				return nil
			}
			latest, err := c.LatestRouterClaim(wirejson.Str(c.Space, "space_id"))
			if err != nil {
				return err
			}
			if wirejson.Str(latest, "claim_id") != wirejson.Str(cl, "claim_id") {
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
		retire := kind == "reconcile" && cl["rewake_required"] == true && wirejson.Str(cl, "state") == "unknown"
		if !retire && !wirejson.Enum("waiting_user", "unknown")(c.Space["state"]) {
			return model.Conflict
		}
		if retire || kind == "reconcile" && wirejson.Str(c.Space, "state") == "unknown" {
			latest, err := c.LatestRouterClaim(wirejson.Str(c.Space, "space_id"))
			if err != nil {
				return err
			}
			if wirejson.Str(latest, "claim_id") != wirejson.Str(cl, "claim_id") {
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

func (c *Request) SettleRouter() error {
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
	if c.UserCreatedSpace() {
		return c.SaveSpace("ready")
	}
	return c.SaveSpace("awaiting_attach")
}
