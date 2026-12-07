package member

import (
	"path/filepath"
	"slices"
	"strings"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *Request) Worker() (model.Object, error) {
	w, err := dal.CollabGet(c.Tx, dal.Workers, wirejson.Str(c.Auth, "subject"))
	if err == model.NotFound {
		return nil, model.Forbidden
	}
	if err != nil {
		return nil, err
	}
	if wirejson.Str(w, "space_id") != c.Params["space"] {
		return nil, model.Forbidden
	}
	return w, nil
}

func (c *Request) Unsettled(worker string) (int, error) {
	var n int
	err := dal.UnsettledWorkerTasks(c.Tx, wirejson.Str(c.Space, "space_id"), worker, worker).Scan(&n)
	return n, err
}

func (c *Request) Attach() (model.Object, error) {
	b := c.Body
	if wirejson.Enum("claude_code", "trae")(b["tool"]) {
		return nil, model.NotReady
	}
	if (wirejson.Has(b, "attach_mode") && b["attach_mode"] != "controlled") || wirejson.Str(b, "tool") != "codex" || !collab.CollabPath(b["cwd"]) || !wirejson.ID(b["session_id"]) || !wirejson.Text(b["attach_proof"]) {
		return nil, model.Invalid
	}
	if wirejson.Str(b, "session_id") != wirejson.Str(c.Auth, "session_id") || filepath.Clean(wirejson.Str(b, "cwd")) != wirejson.Str(c.Auth, "cwd") ||
		collab.CollabDigest([]byte(wirejson.Str(b, "attach_proof"))) != wirejson.Str(c.Auth, "attach_proof_hash") {
		return nil, model.Forbidden
	}
	if wirejson.Str(c.Space, "state") == "finished" || wirejson.Str(c.Space, "state") == "unknown" {
		return nil, model.Conflict
	}
	if !collab.CollabCapabilities(wirejson.Obj(b, "capabilities"), "bind_existing", "input_busy", "exclusive_turn") {
		return nil, model.NotReady
	}
	registered, err := dal.CollabGet(c.Tx, dal.Daemons, wirejson.Str(c.Auth, "daemon_id"))
	if err == model.NotFound {
		return nil, model.NotReady
	}
	if err != nil {
		return nil, err
	}
	if !collab.CollabCapabilities(registered, "bind_existing", "input_busy", "exclusive_turn") ||
		!slices.Contains(wirejson.List(registered, "tools"), "codex") {
		return nil, model.NotReady
	}
	name, err := c.SafeCollabName(wirejson.Str(b, "session_name"))
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = wirejson.Str(c.Auth, "session_name")
	}
	displayName := wirejson.Str(b, "display_name")
	if displayName != "" {
		name, err = c.SafeCollabName(displayName)
		if err != nil {
			return nil, err
		}
	}
	if strings.Contains(name, wirejson.Str(b, "attach_proof")) || strings.Contains(displayName, wirejson.Str(b, "attach_proof")) {
		name, displayName = "", ""
	}
	caps := wirejson.Obj(b, "capabilities")
	caps["self_pull"], caps["self_report"] = false, true
	key := wirejson.Str(c.Auth, "subject")
	existing, err := dal.CollabGet(c.Tx, dal.Workers, key)
	if existing["attach_mode"] == collab.Cooperative {
		return nil, model.Forbidden
	}
	if displayName == "" {
		displayName = wirejson.Str(existing, "display_name")
		if displayName != "" || name == "" {
			name = wirejson.Str(existing, "session_name")
		}
	}
	if err == nil && wirejson.Str(existing, "state") != "detached" {
		previousCaps := wirejson.Obj(existing, "capabilities")
		if previousCaps == nil {
			return nil, model.Conflict
		}
		previousCaps["self_pull"], previousCaps["self_report"] = false, true
		if wirejson.Str(existing, "space_id") != c.Params["space"] || !wirejson.Same(previousCaps, caps) {
			return nil, model.Conflict
		}
		update := !wirejson.Has(existing, "membership_epoch")
		if update {
			existing["attach_mode"], existing["identity_source"], existing["membership_epoch"] = "controlled", "host_verified", int64(1)
		}
		if displayName != "" && displayName != wirejson.Str(existing, "display_name") {
			existing["display_name"] = displayName
			update = true
		}
		if name != wirejson.Str(existing, "session_name") {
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
	epoch := wirejson.Num(c.Auth, "membership_epoch")
	w["attach_mode"], w["identity_source"], w["membership_epoch"] = "controlled", "host_verified", epoch
	if displayName != "" {
		w["display_name"] = displayName
	}
	if err := dal.CollabSave(c.Tx, dal.Workers, key, w); err != nil {
		return nil, err
	}
	if wirejson.Str(c.Space, "state") == "awaiting_attach" {
		return w, c.Dependencies.SaveSpace("ready")
	}
	if existing["state"] == "detached" {
		c.MarkQueuedTasks(key)
	}
	return w, nil
}

func (c *Request) Detach() (model.Object, error) {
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
			return collab.PublicFields(w, "worker_id", "state", "membership_epoch"), nil
		}
		if err := c.Dependencies.CancelCooperativeQueue(w); err != nil {
			return nil, err
		}
	} else if wirejson.Str(c.Space, "state") == "finished" {
		return nil, model.Conflict
	}
	n, err := c.InFlight(wirejson.Str(w, "worker_id"))
	if err != nil {
		return nil, err
	}
	w["state"] = "detached"
	if n != 0 {
		w["state"] = "detaching"
	}
	if err := dal.CollabSave(c.Tx, dal.Workers, wirejson.Str(w, "worker_id"), w); err != nil {
		return nil, err
	}
	if err := c.Dependencies.SettleSpace(); err != nil {
		return nil, err
	}
	if coop {
		return collab.PublicFields(w, "worker_id", "state", "membership_epoch"), nil
	}
	return w, nil
}

func (c *Request) InFlight(worker string) (int, error) {
	var n int
	err := dal.InFlightWorkerTasks(c.Tx, c.Space["space_id"], worker, worker).Scan(&n)
	return n, err
}
