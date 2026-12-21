package member

import (
	"crypto/hmac"
	"encoding/json"
	"path/filepath"
	"strconv"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *request) loadSpawn() (model.Object, model.Object, error) {
	key := c.Params["spawn"]
	sp, err := dal.CollabGet(c.Tx, dal.Spawns, key)
	if err != nil {
		return nil, nil, err
	}
	s, err := dal.CollabGet(c.Tx, dal.Spaces, jsonx.Str(sp, "space_id"))
	if err != nil {
		return nil, nil, err
	}
	return s, sp, nil
}

func (c *request) GetSpawn() (model.Object, error) {
	s, sp, err := c.loadSpawn()
	if err != nil {
		return nil, err
	}
	if jsonx.Str(s, "space_id") != c.Params["space"] {
		return nil, model.Forbidden
	}
	if err := c.expireSpawn(sp); err != nil {
		return nil, err
	}
	return c.PublicSpawn(sp), nil
}

func (c *request) ResolveSpawn() (model.Object, error) {
	s, sp, err := c.loadSpawn()
	if err != nil {
		return nil, err
	}
	if jsonx.Str(s, "owner_id") != jsonx.Str(c.Auth, "subject") {
		return nil, model.Forbidden
	}
	return c.decideSpawn(s, sp)
}

func (c *request) RedeemSpawn() (model.Object, error) {
	s, sp, err := c.loadSpawn()
	if err != nil {
		return nil, err
	}
	if jsonx.Str(s, "owner_id") != jsonx.Str(c.Auth, "owner_id") || jsonx.Str(sp, "daemon_id") != jsonx.Str(c.Auth, "daemon_id") {
		return nil, model.Forbidden
	}
	return c.consumeSpawn(sp)
}

func (c *request) PublicSpawn(sp model.Object) model.Object {
	out := model.Object{}
	for _, k := range []string{"spawn_id", "space_id", "daemon_id", "role", "cwd", "tool", "reason", "state", "expires_at", "binding_hash", "launch_state", "worker_id"} {
		if jsonx.Has(sp, k) {
			out[k] = sp[k]
		}
	}
	if jsonx.Str(sp, "state") == "approved" {
		switch {
		case jsonx.Str(sp, "launch_id") != "":
			out["ticket_state"] = "consumed"
		case jsonx.Num(sp, "expires_at") <= c.Now:
			out["ticket_state"] = "expired"
		default:
			out["ticket_state"] = "available"
		}
	}
	return out
}

func (c *request) RequestSpawn() (model.Object, error) {
	b := c.Body
	if err := policy.CheckControlledAgentType(jsonx.Str(b, "tool")); err != nil {
		return nil, err
	}
	if !protocol.ValidID(b["role"]) || !jsonx.Text(b["reason"]) || !policy.CollabPath(b["cwd"]) {
		return nil, model.Invalid
	}
	if !policy.Within(jsonx.Str(b, "cwd"), jsonx.Obj(c.Space, "scope")) {
		return nil, model.Forbidden
	}
	if jsonx.Str(c.Space, "state") == "finished" {
		return nil, model.Conflict
	}
	key := policy.RandomCollabID()
	cwd := filepath.Clean(jsonx.Str(b, "cwd"))
	deadline := c.Now + collab.CollabTTL.Milliseconds()
	sp := model.Object{"spawn_id": key, "space_id": c.Space["space_id"], "daemon_id": c.Space["daemon_id"], "role": b["role"],
		"cwd": cwd, "tool": b["tool"], "reason": b["reason"], "state": "pending", "expires_at": json.Number(strconv.FormatInt(deadline, 10)), "launch_state": "not_started"}
	approval := protocol.SpawnApproval{
		SpawnID: key, SpaceID: jsonx.Str(sp, "space_id"), DaemonID: jsonx.Str(sp, "daemon_id"),
		Role: jsonx.Str(b, "role"), CWD: cwd, AgentType: jsonx.Str(b, "tool"),
		Reason: jsonx.Str(b, "reason"), ExpiresAt: deadline,
	}
	sp["binding_hash"] = approval.ComputeBindingHash()
	if jsonx.Has(b, "source_item_id") {
		if !protocol.ValidID(b["source_item_id"]) {
			return nil, model.Invalid
		}
		item := jsonx.Str(b, "source_item_id")
		inbox := dal.Inbox{Space: jsonx.Str(c.Space, "space_id"), Router: true}
		var stream string
		var routerOnly bool
		if err := dal.FindInboxStream(c.Tx, inbox, item).Scan(&stream, &routerOnly); err != nil {
			if dal.IsMissing(err) {
				return nil, model.Forbidden
			}
			return nil, err
		}
		sp["source_item_id"] = item
	}
	event := model.Object{"spawn_id": key, "space_id": c.Space["space_id"], "created_at": c.Now, "reason": b["reason"]}
	automatic := c.Space["auto_approve_spawn"] == true
	if automatic {
		event["auto_approved"] = true
	}
	if _, err := c.Dependencies.Event("spawn-request:"+key, "spawn_requested", jsonx.Str(c.Space, "space_id"), 1, event); err != nil {
		return nil, err
	}
	if automatic {
		if err := c.approveSpawn(sp, true); err != nil {
			return nil, err
		}
	} else if err := dal.CollabSave(c.Tx, dal.Spawns, key, sp); err != nil {
		return nil, err
	}
	return model.Object{"spawn_id": key, "state": sp["state"], "expires_at": deadline}, nil
}

func (c *request) expireSpawn(sp model.Object) error {
	if jsonx.Str(sp, "state") != "pending" || jsonx.Num(sp, "expires_at") > c.Now {
		return nil
	}
	sp["state"] = "expired"
	return dal.CollabSave(c.Tx, dal.Spawns, jsonx.Str(sp, "spawn_id"), sp)
}

func (c *request) Approvals() (model.Object, error) {
	items, err := dal.PendingApprovals(c.Tx, c.Auth["subject"])
	if err != nil {
		return nil, err
	}
	out := []model.Object{}
	for _, sp := range items {
		if err := c.expireSpawn(sp); err != nil {
			return nil, err
		}
		if jsonx.Str(sp, "state") == "pending" {
			out = append(out, c.PublicSpawn(sp))
		}
	}
	return model.Object{"items": out}, nil
}

func (c *request) decideSpawn(s, sp model.Object) (model.Object, error) {
	b := c.Body
	if jsonx.Str(b, "binding_hash") != jsonx.Str(sp, "binding_hash") {
		return nil, model.Forbidden
	}
	if !jsonx.Enum("approve", "reject")(b["decision"]) ||
		jsonx.Has(b, "auto_approve_spawn") && !jsonx.Boolean(b["auto_approve_spawn"]) {
		return nil, model.Invalid
	}
	remember := b["auto_approve_spawn"] == true
	if remember && b["decision"] != "approve" {
		return nil, model.Invalid
	}
	want := "approved"
	if jsonx.Str(b, "decision") == "reject" {
		want = "rejected"
	}
	if jsonx.Str(sp, "state") == want {
		if remember {
			return nil, model.Conflict
		}
		return c.PublicSpawn(sp), nil
	}
	if err := c.expireSpawn(sp); err != nil {
		return nil, err
	}
	if jsonx.Str(sp, "state") == "expired" {
		return nil, model.Expired
	}
	if jsonx.Str(sp, "state") != "pending" || jsonx.Str(s, "state") == "finished" {
		return nil, model.Conflict
	}
	c.Space = s
	if want == "approved" {
		if err := c.approveSpawn(sp, false); err != nil {
			return nil, err
		}
		if remember {
			s["auto_approve_spawn"] = true
			s["spawn_verified"] = c.SpawnVerified
			if err := dal.CollabSave(c.Tx, dal.Spaces, jsonx.Str(s, "space_id"), s); err != nil {
				return nil, err
			}
		}
	} else {
		sp["state"] = want
		if err := dal.CollabSave(c.Tx, dal.Spawns, jsonx.Str(sp, "spawn_id"), sp); err != nil {
			return nil, err
		}
	}
	return c.PublicSpawn(sp), nil
}

func (c *request) approveSpawn(sp model.Object, automatic bool) error {
	sp["state"] = "approved"
	sp["spawn_verified"] = c.SpawnVerified || (automatic && c.Space["spawn_verified"] == true)
	notice := c.PublicSpawn(sp)
	if automatic {
		notice["auto_approved"] = true
	}
	work, err := c.Dependencies.Notice("spawn", notice)
	if err != nil {
		return err
	}
	sp["work_id"] = work["work_id"]
	return dal.CollabSave(c.Tx, dal.Spawns, jsonx.Str(sp, "spawn_id"), sp)
}

// The ticket is delivered only through authenticated Daemon work. Binding it
// to the approved work ID makes it useless for any other launch.
func (c *request) ticket(sp model.Object) string {
	return policy.CollabSecret(c.Secret, "approval", jsonx.Str(sp, "spawn_id"), jsonx.Str(sp, "binding_hash"), jsonx.Str(sp, "work_id"))
}

func (c *request) CheckSpawnTicket(sp model.Object) error {
	b := c.Body
	if !protocol.ValidID(b["daemon_instance_id"]) {
		return model.Invalid
	}
	if jsonx.Str(sp, "daemon_id") != jsonx.Str(c.Auth, "daemon_id") || !policy.Within(jsonx.Str(sp, "cwd"), jsonx.Obj(c.Auth, "scope")) {
		return model.Forbidden
	}
	if jsonx.Str(sp, "state") != "approved" || jsonx.Num(sp, "expires_at") <= c.Now || jsonx.Str(b, "binding_hash") != jsonx.Str(sp, "binding_hash") ||
		jsonx.Str(b, "claim_id") != jsonx.Str(sp, "work_id") || !hmac.Equal([]byte(jsonx.Str(b, "approval_ticket")), []byte(c.ticket(sp))) {
		return model.Forbidden
	}
	return nil
}

func (c *request) consumeSpawn(sp model.Object) (model.Object, error) {
	b := c.Body
	cl, err := dal.CollabGet(c.Tx, dal.Claims, jsonx.Str(b, "claim_id"))
	if err == model.NotFound {
		return nil, model.Forbidden
	}
	if err != nil {
		return nil, err
	}
	if jsonx.Str(cl, "spawn_id") != jsonx.Str(sp, "spawn_id") || !c.ControlsClaim(cl) {
		return nil, model.Forbidden
	}
	space, err := dal.CollabGet(c.Tx, dal.Spaces, jsonx.Str(sp, "space_id"))
	if err != nil {
		return nil, err
	}
	if jsonx.Str(space, "owner_id") != jsonx.Str(c.Auth, "owner_id") {
		return nil, model.Forbidden
	}
	if jsonx.Str(sp, "launch_state") != "not_started" {
		return policy.SpawnGrant(sp, false), nil
	}
	if jsonx.Str(space, "state") == "finished" {
		return nil, model.Conflict
	}
	sp["launch_state"], sp["launch_id"], sp["daemon_instance_id"] = "claimed", policy.RandomCollabID(), b["daemon_instance_id"]
	if err := dal.CollabSave(c.Tx, dal.Spawns, jsonx.Str(sp, "spawn_id"), sp); err != nil {
		return nil, err
	}
	cl["launch_id"], cl["daemon_instance_id"] = sp["launch_id"], sp["daemon_instance_id"]
	if err := dal.CollabSave(c.Tx, dal.Claims, jsonx.Str(cl, "claim_id"), cl); err != nil {
		return nil, err
	}
	return policy.SpawnGrant(sp, true), nil
}

func (c *request) spawnClaimEvent(cl model.Object, kind string, e model.Object) error {
	sp, err := dal.CollabGet(c.Tx, dal.Spawns, jsonx.Str(cl, "spawn_id"))
	if err != nil {
		return err
	}
	if jsonx.Str(sp, "launch_id") == "" || jsonx.Str(sp, "launch_id") != jsonx.Str(e, "launch_id") {
		return model.Forbidden
	}
	switch kind {
	case "started", "bound":
		if !jsonx.Enum("claimed", "unknown", "started")(sp["launch_state"]) || !protocol.ValidID(e["session_id"]) ||
			jsonx.Str(sp, "session_id") != "" && jsonx.Str(sp, "session_id") != jsonx.Str(e, "session_id") {
			return model.Conflict
		}
		sp["launch_state"], sp["session_id"], cl["state"] = "started", e["session_id"], "started"
		if kind == "bound" {
			w, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(e, "worker_id"))
			if err != nil {
				return err
			}
			if jsonx.Str(w, "space_id") != jsonx.Str(sp, "space_id") || jsonx.Str(w, "session_id") != jsonx.Str(e, "session_id") ||
				jsonx.Str(w, "cwd") != jsonx.Str(sp, "cwd") || jsonx.Str(w, "state") != "attached" {
				return model.Forbidden
			}
			sp["worker_id"], cl["state"] = w["worker_id"], "completed"
			ready := policy.PublicFields(sp, "spawn_id", "worker_id", "source_item_id", "reason")
			ready["target_role"], ready["delivery_state"], ready["router_only"] = "router", "queued", true
			if _, err := c.Dependencies.Notice("worker_ready", ready); err != nil {
				return err
			}
		}
	case "unknown", "failed":
		if !jsonx.Enum("claimed", "unknown", "started")(sp["launch_state"]) {
			return model.Conflict
		}
		sp["launch_state"], cl["state"] = kind, kind
	default:
		return model.Conflict
	}
	return dal.CollabSave(c.Tx, dal.Spawns, jsonx.Str(sp, "spawn_id"), sp)
}
