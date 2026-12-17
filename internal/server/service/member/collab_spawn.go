package member

import (
	"crypto/hmac"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *Request) Spawn() (model.Object, error) {
	path := c.Route.Path
	if path == "spaces/:space/spawns" {
		return c.RequestSpawn()
	}
	if path == "approvals" {
		return c.Approvals()
	}
	key := c.Params["spawn"]
	sp, err := dal.CollabGet(c.Tx, dal.Spawns, key)
	if err != nil {
		return nil, err
	}
	s, err := dal.CollabGet(c.Tx, dal.Spaces, wirejson.Str(sp, "space_id"))
	if err != nil {
		return nil, err
	}
	switch path {
	case "spaces/:space/spawns/:spawn":
		if wirejson.Str(s, "space_id") != c.Params["space"] || wirejson.Str(c.Auth, "role") == "worker" && !c.Dependencies.Initiator() {
			return nil, model.Forbidden
		}
		if err := c.ExpireSpawn(sp); err != nil {
			return nil, err
		}
		return c.PublicSpawn(sp), nil
	case "approvals/:spawn":
		if wirejson.Str(s, "owner_id") != wirejson.Str(c.Auth, "subject") {
			return nil, model.Forbidden
		}
		return c.DecideSpawn(s, sp)
	case "spawns/:spawn/consume":
		if wirejson.Str(s, "owner_id") != wirejson.Str(c.Auth, "owner_id") || wirejson.Str(sp, "daemon_id") != wirejson.Str(c.Auth, "daemon_id") {
			return nil, model.Forbidden
		}
		return c.ConsumeSpawn(sp)
	}
	return nil, model.NotFound
}

func (c *Request) PublicSpawn(sp model.Object) model.Object {
	out := model.Object{}
	for _, k := range []string{"spawn_id", "space_id", "daemon_id", "role", "cwd", "tool", "reason", "state", "expires_at", "binding_hash", "launch_state", "worker_id"} {
		if wirejson.Has(sp, k) {
			out[k] = sp[k]
		}
	}
	if wirejson.Str(sp, "state") == "approved" {
		switch {
		case wirejson.Str(sp, "launch_id") != "":
			out["ticket_state"] = "consumed"
		case wirejson.Num(sp, "expires_at") <= c.Now:
			out["ticket_state"] = "expired"
		default:
			out["ticket_state"] = "available"
		}
	}
	return out
}

// CollabSpawnBinding implements the approval binding used by Server and Daemon.
func (c *Request) RequestSpawn() (model.Object, error) {
	b := c.Body
	if wirejson.Enum("claude_code", "trae")(b["tool"]) {
		return nil, model.NotReady
	}
	if wirejson.Str(b, "tool") != "codex" || !wirejson.ID(b["role"]) || !wirejson.Text(b["reason"]) || !collab.CollabPath(b["cwd"]) {
		return nil, model.Invalid
	}
	if !collab.Within(wirejson.Str(b, "cwd"), wirejson.Obj(c.Space, "scope")) {
		return nil, model.Forbidden
	}
	if wirejson.Str(c.Space, "state") == "finished" {
		return nil, model.Conflict
	}
	key := collab.RandomCollabID()
	cwd := filepath.Clean(wirejson.Str(b, "cwd"))
	deadline := c.Now + collab.CollabTTL.Milliseconds()
	sp := model.Object{"spawn_id": key, "space_id": c.Space["space_id"], "daemon_id": c.Space["daemon_id"], "role": b["role"],
		"cwd": cwd, "tool": b["tool"], "reason": b["reason"], "state": "pending", "expires_at": json.Number(strconv.FormatInt(deadline, 10)), "launch_state": "not_started"}
	sp["binding_hash"] = wirejson.CollabSpawnBinding(key, wirejson.Str(sp, "space_id"), wirejson.Str(sp, "daemon_id"), wirejson.Str(b, "role"), cwd, wirejson.Str(b, "tool"), wirejson.Str(b, "reason"), deadline)
	if wirejson.Has(b, "source_item_id") {
		if !wirejson.ID(b["source_item_id"]) {
			return nil, model.Invalid
		}
		item := wirejson.Str(b, "source_item_id")
		inbox := dal.Inbox{Space: wirejson.Str(c.Space, "space_id"), Router: true}
		var stream string
		var routerOnly bool
		if err := dal.FindInboxStream(c.Tx, inbox, item).Scan(&stream, &routerOnly); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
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
	if _, err := c.Dependencies.Event("spawn-request:"+key, "spawn_requested", wirejson.Str(c.Space, "space_id"), 1, event); err != nil {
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

func (c *Request) ExpireSpawn(sp model.Object) error {
	if wirejson.Str(sp, "state") != "pending" || wirejson.Num(sp, "expires_at") > c.Now {
		return nil
	}
	sp["state"] = "expired"
	return dal.CollabSave(c.Tx, dal.Spawns, wirejson.Str(sp, "spawn_id"), sp)
}

func (c *Request) Approvals() (model.Object, error) {
	items, err := dal.PendingApprovals(c.Tx, c.Auth["subject"])
	if err != nil {
		return nil, err
	}
	out := []model.Object{}
	for _, sp := range items {
		if err := c.ExpireSpawn(sp); err != nil {
			return nil, err
		}
		if wirejson.Str(sp, "state") == "pending" {
			out = append(out, c.PublicSpawn(sp))
		}
	}
	return model.Object{"items": out}, nil
}

func (c *Request) DecideSpawn(s, sp model.Object) (model.Object, error) {
	b := c.Body
	if wirejson.Str(b, "binding_hash") != wirejson.Str(sp, "binding_hash") {
		return nil, model.Forbidden
	}
	if !wirejson.Enum("approve", "reject")(b["decision"]) ||
		wirejson.Has(b, "auto_approve_spawn") && !wirejson.Boolean(b["auto_approve_spawn"]) {
		return nil, model.Invalid
	}
	remember := b["auto_approve_spawn"] == true
	if remember && b["decision"] != "approve" {
		return nil, model.Invalid
	}
	want := "approved"
	if wirejson.Str(b, "decision") == "reject" {
		want = "rejected"
	}
	if wirejson.Str(sp, "state") == want {
		if remember {
			return nil, model.Conflict
		}
		return c.PublicSpawn(sp), nil
	}
	if err := c.ExpireSpawn(sp); err != nil {
		return nil, err
	}
	if wirejson.Str(sp, "state") == "expired" {
		return nil, model.Expired
	}
	if wirejson.Str(sp, "state") != "pending" || wirejson.Str(s, "state") == "finished" {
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
			if err := dal.CollabSave(c.Tx, dal.Spaces, wirejson.Str(s, "space_id"), s); err != nil {
				return nil, err
			}
		}
	} else {
		sp["state"] = want
		if err := dal.CollabSave(c.Tx, dal.Spawns, wirejson.Str(sp, "spawn_id"), sp); err != nil {
			return nil, err
		}
	}
	return c.PublicSpawn(sp), nil
}

func (c *Request) approveSpawn(sp model.Object, automatic bool) error {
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
	return dal.CollabSave(c.Tx, dal.Spawns, wirejson.Str(sp, "spawn_id"), sp)
}

// The ticket is delivered only through authenticated Daemon work. Binding it
// to the approved work ID makes it useless for any other launch.
func (c *Request) Ticket(sp model.Object) string {
	return collab.CollabSecret(c.Secret, "approval", wirejson.Str(sp, "spawn_id"), wirejson.Str(sp, "binding_hash"), wirejson.Str(sp, "work_id"))
}

func (c *Request) CheckSpawnTicket(sp model.Object) error {
	b := c.Body
	if !wirejson.ID(b["daemon_instance_id"]) {
		return model.Invalid
	}
	if wirejson.Str(sp, "daemon_id") != wirejson.Str(c.Auth, "daemon_id") || !collab.Within(wirejson.Str(sp, "cwd"), wirejson.Obj(c.Auth, "scope")) {
		return model.Forbidden
	}
	if wirejson.Str(sp, "state") != "approved" || wirejson.Num(sp, "expires_at") <= c.Now || wirejson.Str(b, "binding_hash") != wirejson.Str(sp, "binding_hash") ||
		wirejson.Str(b, "claim_id") != wirejson.Str(sp, "work_id") || !hmac.Equal([]byte(wirejson.Str(b, "approval_ticket")), []byte(c.Ticket(sp))) {
		return model.Forbidden
	}
	return nil
}

func (c *Request) ConsumeSpawn(sp model.Object) (model.Object, error) {
	b := c.Body
	cl, err := dal.CollabGet(c.Tx, dal.Claims, wirejson.Str(b, "claim_id"))
	if err == model.NotFound {
		return nil, model.Forbidden
	}
	if err != nil {
		return nil, err
	}
	if wirejson.Str(cl, "spawn_id") != wirejson.Str(sp, "spawn_id") || !c.ControlsClaim(cl) {
		return nil, model.Forbidden
	}
	space, err := dal.CollabGet(c.Tx, dal.Spaces, wirejson.Str(sp, "space_id"))
	if err != nil {
		return nil, err
	}
	if wirejson.Str(space, "owner_id") != wirejson.Str(c.Auth, "owner_id") {
		return nil, model.Forbidden
	}
	if wirejson.Str(sp, "launch_state") != "not_started" {
		return collab.SpawnGrant(sp, false), nil
	}
	if wirejson.Str(space, "state") == "finished" {
		return nil, model.Conflict
	}
	sp["launch_state"], sp["launch_id"], sp["daemon_instance_id"] = "claimed", collab.RandomCollabID(), b["daemon_instance_id"]
	if err := dal.CollabSave(c.Tx, dal.Spawns, wirejson.Str(sp, "spawn_id"), sp); err != nil {
		return nil, err
	}
	cl["launch_id"], cl["daemon_instance_id"] = sp["launch_id"], sp["daemon_instance_id"]
	if err := dal.CollabSave(c.Tx, dal.Claims, wirejson.Str(cl, "claim_id"), cl); err != nil {
		return nil, err
	}
	return collab.SpawnGrant(sp, true), nil
}

func (c *Request) SpawnClaimEvent(cl model.Object, kind string, e model.Object) error {
	sp, err := dal.CollabGet(c.Tx, dal.Spawns, wirejson.Str(cl, "spawn_id"))
	if err != nil {
		return err
	}
	if wirejson.Str(sp, "launch_id") == "" || wirejson.Str(sp, "launch_id") != wirejson.Str(e, "launch_id") {
		return model.Forbidden
	}
	switch kind {
	case "started", "bound":
		if !wirejson.Enum("claimed", "unknown", "started")(sp["launch_state"]) || !wirejson.ID(e["session_id"]) ||
			wirejson.Str(sp, "session_id") != "" && wirejson.Str(sp, "session_id") != wirejson.Str(e, "session_id") {
			return model.Conflict
		}
		sp["launch_state"], sp["session_id"], cl["state"] = "started", e["session_id"], "started"
		if kind == "bound" {
			w, err := dal.CollabGet(c.Tx, dal.Workers, wirejson.Str(e, "worker_id"))
			if err != nil {
				return err
			}
			if wirejson.Str(w, "space_id") != wirejson.Str(sp, "space_id") || wirejson.Str(w, "session_id") != wirejson.Str(e, "session_id") ||
				wirejson.Str(w, "cwd") != wirejson.Str(sp, "cwd") || wirejson.Str(w, "state") != "attached" {
				return model.Forbidden
			}
			sp["worker_id"], cl["state"] = w["worker_id"], "completed"
			ready := collab.PublicFields(sp, "spawn_id", "worker_id", "source_item_id", "reason")
			ready["target_role"], ready["delivery_state"], ready["router_only"] = "router", "queued", true
			if _, err := c.Dependencies.Notice("worker_ready", ready); err != nil {
				return err
			}
		}
	case "unknown", "failed":
		if !wirejson.Enum("claimed", "unknown", "started")(sp["launch_state"]) {
			return model.Conflict
		}
		sp["launch_state"], cl["state"] = kind, kind
	default:
		return model.Conflict
	}
	return dal.CollabSave(c.Tx, dal.Spawns, wirejson.Str(sp, "spawn_id"), sp)
}
