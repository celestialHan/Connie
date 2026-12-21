package member

import (
	"path/filepath"
	"strings"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *request) Worker() (model.Object, error) {
	w, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(c.Auth, "subject"))
	if err == model.NotFound {
		return nil, model.Forbidden
	}
	if err != nil {
		return nil, err
	}
	if jsonx.Str(w, "space_id") != c.Params["space"] {
		return nil, model.Forbidden
	}
	return w, nil
}

func (c *request) Unsettled(worker string) (int, error) {
	var n int
	err := dal.UnsettledWorkerTasks(c.Tx, jsonx.Str(c.Space, "space_id"), worker, worker).Scan(&n)
	return n, err
}

func (c *request) controlledCapabilities() (model.Object, error) {
	caps, err := dal.CollabGet(c.Tx, dal.Daemons, jsonx.Str(c.Auth, "daemon_id"))
	if err == model.NotFound || err == nil && len(policy.RegisteredAgentTypes(caps)) == 0 {
		return nil, model.NotReady
	}
	return caps, err
}

func (c *request) Attach() (model.Object, error) {
	b := c.Body
	if err := policy.CheckControlledAgentType(jsonx.Str(b, "tool")); err != nil {
		return nil, err
	}
	if (jsonx.Has(b, "attach_mode") && b["attach_mode"] != "controlled") || !policy.CollabPath(b["cwd"]) || !protocol.ValidID(b["session_id"]) || !jsonx.Text(b["attach_proof"]) {
		return nil, model.Invalid
	}
	if jsonx.Str(b, "session_id") != jsonx.Str(c.Auth, "session_id") || filepath.Clean(jsonx.Str(b, "cwd")) != jsonx.Str(c.Auth, "cwd") ||
		policy.CollabDigest([]byte(jsonx.Str(b, "attach_proof"))) != jsonx.Str(c.Auth, "attach_proof_hash") {
		return nil, model.Forbidden
	}
	if jsonx.Str(c.Space, "state") == "finished" || jsonx.Str(c.Space, "state") == "unknown" {
		return nil, model.Conflict
	}
	if !policy.CollabCapabilities(jsonx.Obj(b, "capabilities"), "bind_existing", "input_busy", "exclusive_turn") {
		return nil, model.NotReady
	}
	registered, err := c.controlledCapabilities()
	if err != nil {
		return nil, err
	}
	if !policy.CollabCapabilities(registered, "bind_existing", "input_busy", "exclusive_turn") ||
		!policy.HasControlledAgentType(registered, jsonx.Str(b, "tool")) {
		return nil, model.NotReady
	}
	name, err := c.SafeCollabName(jsonx.Str(b, "session_name"))
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = jsonx.Str(c.Auth, "session_name")
	}
	displayName := jsonx.Str(b, "display_name")
	if displayName != "" {
		name, err = c.SafeCollabName(displayName)
		if err != nil {
			return nil, err
		}
	}
	if strings.Contains(name, jsonx.Str(b, "attach_proof")) || strings.Contains(displayName, jsonx.Str(b, "attach_proof")) {
		name, displayName = "", ""
	}
	caps := jsonx.Obj(b, "capabilities")
	caps["self_pull"], caps["self_report"] = false, true
	key := jsonx.Str(c.Auth, "subject")
	existing, err := dal.CollabGet(c.Tx, dal.Workers, key)
	if existing["attach_mode"] == collab.Cooperative {
		return nil, model.Forbidden
	}
	if displayName == "" {
		displayName = jsonx.Str(existing, "display_name")
		if displayName != "" || name == "" {
			name = jsonx.Str(existing, "session_name")
		}
	}
	if err == nil && jsonx.Str(existing, "state") != "detached" {
		previousCaps := jsonx.Obj(existing, "capabilities")
		if previousCaps == nil {
			return nil, model.Conflict
		}
		previousCaps["self_pull"], previousCaps["self_report"] = false, true
		if jsonx.Str(existing, "space_id") != c.Params["space"] || !protocol.EqualJSON(previousCaps, caps) {
			return nil, model.Conflict
		}
		update := !jsonx.Has(existing, "membership_epoch")
		if update {
			existing["attach_mode"], existing["identity_source"], existing["membership_epoch"] = "controlled", "host_verified", int64(1)
		}
		if displayName != "" && displayName != jsonx.Str(existing, "display_name") {
			existing["display_name"] = displayName
			update = true
		}
		if name != jsonx.Str(existing, "session_name") {
			existing["session_name"] = name
			update = true
		}
		if update {
			return existing, dal.CollabSave(c.Tx, dal.Workers, key, existing)
		}
		return existing, nil
	}
	if err != nil && err != model.NotFound {
		return nil, err
	}
	var n int
	if err = dal.ActiveSessionCount(c.Tx, c.Auth["daemon_id"], b["tool"], b["session_id"]).Scan(&n); err != nil {
		return nil, err
	}
	if n != 0 {
		return nil, model.Conflict
	}
	w := model.Object{"worker_id": key, "space_id": c.Params["space"], "daemon_id": c.Auth["daemon_id"], "tool": b["tool"],
		"session_id": b["session_id"], "cwd": c.Auth["cwd"], "state": "attached", "capabilities": b["capabilities"]}
	if name != "" {
		w["session_name"] = name
	}
	epoch := jsonx.Num(c.Auth, "membership_epoch")
	w["attach_mode"], w["identity_source"], w["membership_epoch"] = "controlled", "host_verified", epoch
	if displayName != "" {
		w["display_name"] = displayName
	}
	if err := dal.CollabSave(c.Tx, dal.Workers, key, w); err != nil {
		return nil, err
	}
	if jsonx.Str(c.Space, "state") == "awaiting_attach" {
		return w, c.Dependencies.SaveSpace("ready")
	}
	return w, nil
}

func (c *request) Detach() (model.Object, error) {
	w, err := c.Worker()
	if err != nil {
		return nil, err
	}
	coop := w["attach_mode"] == collab.Cooperative
	if coop != (c.Auth["attach_mode"] == collab.Cooperative) {
		return nil, model.Forbidden
	}
	if coop {
		if w["state"] == "detached" {
			return policy.PublicFields(w, "worker_id", "state", "membership_epoch"), nil
		}
		if err := c.Dependencies.CancelCooperativeQueue(w); err != nil {
			return nil, err
		}
	} else if jsonx.Str(c.Space, "state") == "finished" {
		return nil, model.Conflict
	}
	n, err := c.InFlight(jsonx.Str(w, "worker_id"))
	if err != nil {
		return nil, err
	}
	w["state"] = "detached"
	if n != 0 {
		w["state"] = "detaching"
	}
	if err := dal.CollabSave(c.Tx, dal.Workers, jsonx.Str(w, "worker_id"), w); err != nil {
		return nil, err
	}
	if err := c.Dependencies.SettleSpace(); err != nil {
		return nil, err
	}
	if coop {
		return policy.PublicFields(w, "worker_id", "state", "membership_epoch"), nil
	}
	return w, nil
}

func (c *request) InFlight(worker string) (int, error) {
	var n int
	err := dal.InFlightWorkerTasks(c.Tx, c.Space["space_id"], worker, worker).Scan(&n)
	return n, err
}
