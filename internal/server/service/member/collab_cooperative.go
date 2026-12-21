package member

import (
	"context"

	"connie/internal/infra/jsonx"
	"connie/internal/infra/textnorm"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *request) checkCooperativeToken(auth model.Object, allowDetached bool) error {
	w, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(auth, "subject"))
	if err != nil && err != model.NotFound {
		return err
	}
	if jsonx.Str(w, "attach_mode") != collab.Cooperative || w["space_id"] != auth["space_id"] ||
		w["session_id"] != auth["session_id"] || w["registration_grant"] != auth["grant_id"] ||
		jsonx.Num(w, "membership_epoch") != jsonx.Num(auth, "membership_epoch") {
		return model.Forbidden
	}
	if jsonx.Str(w, "state") == "detached" && !allowDetached {
		return model.Forbidden
	}
	return nil
}

func (c *request) CooperativeRegistration() (model.Object, error) {
	b := c.Body
	if !jsonx.Shape(b, map[string]jsonx.Rule{"request_id": protocol.ValidID, "session_id": protocol.ValidID, "cwd": policy.CollabPath, "display_name": jsonx.Text, "registration_hash": protocol.ValidHash},
		map[string]jsonx.Rule{"tool": jsonx.Enum("codex", "claude_code", "trae"), "session_name": jsonx.Text}) ||
		!policy.ValidLogicalSession(jsonx.Str(b, "session_id")) {
		return nil, model.Invalid
	}
	if !jsonx.Enum("awaiting_attach", "ready", "running", "waiting_user", "unknown")(c.Space["state"]) {
		return nil, model.NotReady
	}
	session := jsonx.Str(b, "session_id")
	agentType := jsonx.Str(b, "tool")
	if agentType == "" {
		agentType = "codex"
	}
	key := policy.CollabWorkerSubject(jsonx.Str(c.Auth, "daemon_id"), jsonx.Str(c.Auth, "owner_id"), session, c.Params["space"])
	old, err := dal.CollabGet(c.Tx, dal.Workers, key)
	if err != nil && err != model.NotFound {
		return nil, err
	}
	if old != nil && old["attach_mode"] != collab.Cooperative {
		return nil, collab.BindingConflict
	}
	grant := policy.CollabDigest([]byte(c.Secret))
	title := policy.CleanNativeSessionTitle(jsonx.Str(b, "session_name"))
	if jsonx.Str(old, "state") == "attached" {
		// An owner rename retains the original registration name for binding checks.
		nameHash := jsonx.Str(old, "registration_name_hash")
		ownerRenamed := nameHash != ""
		if !ownerRenamed {
			nameHash = policy.CollabDigest([]byte(textnorm.NFC(jsonx.Str(old, "display_name"))))
		}
		if old["cwd"] != b["cwd"] || nameHash != policy.CollabDigest([]byte(jsonx.Str(b, "display_name"))) ||
			old["registration_hash"] != b["registration_hash"] || old["registration_grant"] != grant || old["tool"] != agentType {
			return nil, collab.BindingConflict
		}
		if !ownerRenamed && title != "" && title != jsonx.Str(old, "session_name") {
			old["session_name"] = title
			if err := dal.CollabSave(c.Tx, dal.Workers, key, old); err != nil {
				return nil, err
			}
		}
		return c.RegistrationView(old)
	}
	var epoch int64
	var active int
	err = dal.RegistrationHistory(c.Tx, c.Auth["daemon_id"], session).Scan(&epoch, &active)
	if err != nil {
		return nil, err
	}
	if active != 0 {
		return nil, collab.BindingConflict
	}
	var reused bool
	if err := dal.HasRetainedRegistration(c.Tx, c.Auth["daemon_id"], session, b["registration_hash"]).Scan(&reused); err != nil {
		return nil, err
	}
	if reused {
		return nil, model.Forbidden
	}
	if _, err := dal.RetainRegistration(c.Tx, c.Auth["daemon_id"], session, b["registration_hash"]); err != nil {
		return nil, err
	}
	w := model.Object{"worker_id": key, "space_id": c.Params["space"], "daemon_id": c.Auth["daemon_id"], "session_id": session,
		"tool": agentType, "cwd": b["cwd"], "display_name": b["display_name"], "attach_mode": collab.Cooperative, "membership_epoch": epoch + 1,
		"state": "attached", "identity_source": "local_registration", "registration_hash": b["registration_hash"], "registration_grant": grant,
		"last_seen_at": c.Now,
		"capabilities": model.Object{"bind_existing": false, "input_busy": false, "exclusive_turn": false, "steer_supported": false, "self_pull": true, "self_report": true}}
	if title != "" {
		w["session_name"] = title
	}
	if err := dal.CollabSave(c.Tx, dal.Workers, key, w); err != nil {
		return nil, err
	}
	if jsonx.Str(c.Space, "state") == "awaiting_attach" {
		if err := c.Dependencies.SaveSpace("ready"); err != nil {
			return nil, err
		}
	}
	if jsonx.Str(c.Space, "state") == "ready" {
		if err := c.Dependencies.QueueIdleRouterWake(); err != nil {
			return nil, err
		}
	}
	names := policy.PublicFields(w, "session_name", "display_name")
	if err := c.Dependencies.RedactUserText(context.Background(), names); err != nil {
		return nil, err
	}
	if _, err := c.Dependencies.Notice(model.WorkerJoinedNotice, model.Object{
		"target_role": "router", "delivery_state": "queued", "router_only": true,
		"worker_id": key, "tool": agentType, "session_name": policy.WorkerSessionName(w, names),
	}); err != nil {
		return nil, err
	}
	return c.RegistrationView(w)
}

func (c *request) RegistrationView(w model.Object) (model.Object, error) {
	out := policy.PublicFields(w, "worker_id", "space_id", "session_id", "cwd", "display_name", "attach_mode", "membership_epoch", "state", "identity_source", "capabilities", "tool")
	out["display_name"] = textnorm.NFC(jsonx.Str(w, "display_name"))
	out["router_state"] = "unavailable"
	cl, err := c.Dependencies.LatestRouterClaim(c.Params["space"])
	if err != nil {
		return nil, err
	}
	if cl["state"] == "started" {
		out["router_state"] = "available"
	}
	return out, nil
}

func (c *request) cooperativeCredential(auth model.Object) error {
	b := c.Body
	if !jsonx.Shape(b, map[string]jsonx.Rule{"request_id": protocol.ValidID, "role": jsonx.Enum("worker"), "space_id": protocol.ValidID, "session_id": protocol.ValidID,
		"attach_mode": jsonx.Enum(collab.Cooperative), "membership_epoch": jsonx.Integer(1, 1<<62), "registration_hash": protocol.ValidHash},
		map[string]jsonx.Rule{"task_id": protocol.ValidID, "claim_id": protocol.ValidID}) {
		return model.Invalid
	}
	w, err := c.DaemonMembership(b)
	if err != nil {
		return err
	}
	auth["subject"], auth["session_id"], auth["attach_mode"], auth["membership_epoch"] = w["worker_id"], w["session_id"], collab.Cooperative, w["membership_epoch"]
	auth["commands"] = []string{"spaces/:space", model.WorkerInboxRoute, model.WorkerInboxItemRoute, model.WorkerInboxAckRoute,
		"spaces/:space/workers/:worker/claims", model.RouterMessageRoute, model.WorkerReplyRoute, "spaces/:space/workers/:worker/detach"}
	if tid := jsonx.Str(b, "task_id"); tid != "" {
		t, err := dal.CollabGet(c.Tx, dal.Tasks, tid)
		if err != nil {
			return err
		}
		if t["worker_id"] != w["worker_id"] || t["space_id"] != w["space_id"] || t["execution_mode"] != collab.Cooperative ||
			jsonx.Num(t, "membership_epoch") != jsonx.Num(w, "membership_epoch") || jsonx.Str(t, "claim_id") == "" || t["claim_id"] != b["claim_id"] {
			return model.Forbidden
		}
		auth["task_id"], auth["claim_id"], auth["scope"] = tid, t["claim_id"], t["scope"]
		auth["commands"] = []string{"spaces/:space/tasks/:task/reports", "spaces/:space/tasks/:task/artifacts", "spaces/:space/tasks/:task/artifacts/:artifact"}
	} else if jsonx.Has(b, "claim_id") || w["state"] == "detached" {
		return model.Forbidden
	}
	return nil
}

func (c *request) DaemonMembership(b model.Object) (model.Object, error) {
	key := policy.CollabWorkerSubject(jsonx.Str(c.Auth, "daemon_id"), jsonx.Str(c.Auth, "owner_id"), jsonx.Str(b, "session_id"), jsonx.Str(b, "space_id"))
	w, err := dal.CollabGet(c.Tx, dal.Workers, key)
	if err != nil && err != model.NotFound {
		return nil, err
	}
	epoch := jsonx.Num(w, "membership_epoch")
	if c.Route.Path == model.CooperativeMembershipRoute && jsonx.Has(w, "removed_at") {
		// The former daemon binding may confirm detachment with its original epoch.
		epoch--
		w["membership_epoch"] = epoch
	}
	if w["attach_mode"] != collab.Cooperative || w["registration_hash"] != b["registration_hash"] ||
		w["registration_grant"] != policy.CollabDigest([]byte(c.Secret)) || epoch != jsonx.Num(b, "membership_epoch") {
		return nil, model.Forbidden
	}
	return w, nil
}

func (c *request) RefreshWorkerPresence() error {
	if c.Auth["attach_mode"] == collab.Cooperative {
		w, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(c.Auth, "subject"))
		if err != nil {
			return err
		}
		if w["state"] != "detached" {
			w["last_seen_at"] = c.Now
			return dal.CollabSave(c.Tx, dal.Workers, jsonx.Str(w, "worker_id"), w)
		}
	}
	return nil
}
