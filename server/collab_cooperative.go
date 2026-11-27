package server

import (
	"database/sql"
	"errors"
	"time"
)

func (c *collabCall) registerCooperative() (Object, error) {
	b := c.body
	session, cwd := str(b, "session_id"), str(b, "cwd")
	if !id(session) || !collabPath(cwd) || !hash(b["registration_hash"]) || !within(cwd, obj(c.space, "scope")) {
		return nil, forbidden
	}
	if !enum("awaiting_attach", "ready", "running", "waiting_user")(c.space["state"]) {
		return nil, conflict
	}
	name, err := c.safeCollabName(str(b, "display_name"))
	if err != nil {
		return nil, err
	}
	space := c.p["space"]
	key := collabWorkerSubject(str(c.auth, "daemon_id"), str(c.auth, "owner_id"), session, space)
	old, err := collabGet(c.tx, workers, key)
	if err != nil && err != notFound {
		return nil, err
	}
	if old != nil {
		if str(old, "attach_mode") != "cooperative" || str(old, "cwd") != cwd || old["registration_hash"] != b["registration_hash"] {
			return nil, conflict
		}
		if str(old, "state") == "attached" {
			return cooperativeMemberView(old), nil
		}
		if str(old, "state") != "detached" {
			return nil, conflict
		}
	}
	var occupied bool
	if err := c.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_worker WHERE json_extract(data,'$.daemon_id')=?
  AND json_extract(data,'$.session_id')=? AND json_extract(data,'$.state')!='detached')`, c.auth["daemon_id"], session).Scan(&occupied); err != nil {
		return nil, err
	}
	if occupied {
		return nil, conflict
	}
	worker := Object{"worker_id": key, "space_id": space, "daemon_id": c.auth["daemon_id"], "session_id": session,
		"cwd": cwd, "tool": "codex", "state": "attached", "attach_mode": "cooperative", "identity_source": "connie",
		"membership_epoch": membershipEpoch(old) + 1, "registration_hash": b["registration_hash"],
		"capabilities": Object{"self_report": true, "steer_supported": false, "intervenable": false}}
	if name != "" {
		worker["display_name"], worker["session_name"] = name, name
	}
	if err := collabSave(c.tx, workers, key, worker); err != nil {
		return nil, err
	}
	if c.space["state"] == "awaiting_attach" {
		if err := c.saveSpace("ready"); err != nil {
			return nil, err
		}
	}
	return cooperativeMemberView(worker), nil
}

func membershipEpoch(member Object) int64 {
	if !has(member, "membership_epoch") {
		return 0
	}
	return num(member, "membership_epoch")
}

func cooperativeMemberView(w Object) Object {
	return publicFields(w, "worker_id", "space_id", "daemon_id", "session_id", "cwd", "tool", "state", "attach_mode",
		"identity_source", "membership_epoch", "capabilities", "display_name", "session_name")
}

func (c *collabCall) issueCooperative() (Object, error) {
	b := c.body
	if str(b, "role") != "worker" || !id(b["worker_id"]) || !hash(b["registration_hash"]) {
		return nil, forbidden
	}
	w, err := collabGet(c.tx, workers, str(b, "worker_id"))
	if err != nil {
		return nil, err
	}
	if str(w, "attach_mode") != "cooperative" || w["daemon_id"] != c.auth["daemon_id"] || w["registration_hash"] != b["registration_hash"] ||
		w["space_id"] != b["space_id"] || w["session_id"] != b["session_id"] || membershipEpoch(w) != num(b, "membership_epoch") {
		return nil, forbidden
	}
	s, err := collabGet(c.tx, spaces, str(w, "space_id"))
	if err != nil {
		return nil, err
	}
	if s["owner_id"] != c.auth["owner_id"] || !narrower(obj(s, "scope"), obj(c.auth, "scope")) {
		return nil, forbidden
	}
	auth := Object{"role": "worker", "attach_mode": "cooperative", "subject": w["worker_id"], "space_id": w["space_id"],
		"session_id": w["session_id"], "cwd": w["cwd"], "membership_epoch": w["membership_epoch"], "daemon_id": w["daemon_id"],
		"grant_id": collabDigest([]byte(c.secret)), "controller": c.auth["subject"], "owner_id": c.auth["owner_id"],
		"server_epoch": c.s.serverEpoch, "expires_at": c.now + int64(30*time.Minute/time.Millisecond), "scope": s["scope"]}
	if task := str(b, "task_id"); task != "" {
		t, err := collabGet(c.tx, tasks, task)
		if err != nil {
			return nil, err
		}
		if !enum("attached", "detaching", "detached")(w["state"]) || w["state"] == "detached" && !terminal(str(t, "state")) || t["worker_id"] != w["worker_id"] || str(t, "claim_id") == "" ||
			t["claim_id"] != b["claim_id"] || str(t, "attach_mode") != "cooperative" || t["membership_epoch"] != w["membership_epoch"] {
			return nil, forbidden
		}
		auth["task_id"], auth["claim_id"], auth["scope"] = task, t["claim_id"], t["scope"]
		auth["commands"] = []string{"spaces/:space/tasks/:task/reports", "spaces/:space/tasks/:task/artifacts", "spaces/:space/tasks/:task/artifacts/:artifact"}
	} else {
		if !enum("attached", "detaching", "detached")(w["state"]) {
			return nil, forbidden
		}
		auth["commands"] = []string{"spaces/:space", "spaces/:space/wake", "spaces/:space/questions", "spaces/:space/workers/:worker/inbox",
			"spaces/:space/workers/:worker/claims", "spaces/:space/workers/:worker/detach", "spaces/:space/workers/:worker/inbox/:item/ack"}
	}
	nonce := randomCollabID()
	value := collabSecret(c.secret, "token", nonce)
	if err := collabSave(c.tx, tokens, collabDigest([]byte(value)), auth); err != nil {
		return nil, err
	}
	return Object{"nonce": nonce, "expires_at": auth["expires_at"]}, nil
}

func (c *collabCall) verifyCooperative() error {
	w, err := collabGet(c.tx, workers, str(c.auth, "subject"))
	if err != nil {
		return err
	}
	if str(w, "attach_mode") != "cooperative" || w["membership_epoch"] != c.auth["membership_epoch"] || w["session_id"] != c.auth["session_id"] ||
		w["space_id"] != c.auth["space_id"] || w["daemon_id"] != c.auth["daemon_id"] {
		return forbidden
	}
	return nil
}

func (c *collabCall) cooperativeInbox() (Object, error) {
	if str(c.auth, "attach_mode") != "cooperative" {
		return nil, forbidden
	}
	worker, err := c.worker()
	if err != nil {
		return nil, err
	}
	if !enum("attached", "detaching")(worker["state"]) {
		return nil, notReady
	}
	// Current work remains visible until claimed or cancelled.
	items, err := collabRows(c.tx, `SELECT data FROM collab_task WHERE json_extract(data,'$.space_id')=? AND
  json_extract(data,'$.worker_id')=? AND json_extract(data,'$.attach_mode')='cooperative' AND
  json_extract(data,'$.state') IN ('accepted','running') ORDER BY rowid LIMIT 100`, c.p["space"], worker["worker_id"])
	if err != nil {
		return nil, err
	}
	messages, err := collabRows(c.tx, `SELECT json_set(e.data,'$.cursor',e.cursor) FROM collab_event e
  WHERE e.space_id=? AND e.cursor>? AND e.kind='reply' AND json_extract(e.data,'$.worker_id')=?
  AND json_extract(e.data,'$.target_role')='worker' ORDER BY e.cursor LIMIT 25`, c.p["space"], c.after, worker["worker_id"])
	if err != nil {
		return nil, err
	}
	more := len(messages) > 24
	if more {
		messages = messages[:24]
	}
	cursor := c.after
	if len(messages) > 0 {
		cursor = num(messages[len(messages)-1], "cursor")
	}
	return Object{"items": items, "messages": messages, "next_cursor": cursor, "has_more": more}, nil
}

func (c *collabCall) cooperativeClaim() (Object, error) {
	if str(c.auth, "attach_mode") != "cooperative" || !id(c.body["task_id"]) {
		return nil, forbidden
	}
	w, err := c.worker()
	if err != nil {
		return nil, err
	}
	if w["state"] != "attached" || !enum("ready", "running", "waiting_user")(c.space["state"]) {
		return nil, notReady
	}
	key := str(c.body, "task_id")
	t, err := collabGet(c.tx, tasks, key)
	if err != nil {
		return nil, err
	}
	if t["space_id"] != w["space_id"] || t["worker_id"] != w["worker_id"] || str(t, "attach_mode") != "cooperative" ||
		!within(str(w, "cwd"), obj(t, "scope")) || !narrower(obj(t, "scope"), obj(c.auth, "scope")) {
		return nil, forbidden
	}
	if str(t, "state") == "running" && t["membership_epoch"] == w["membership_epoch"] {
		return publicFields(t, "claim_id", "task_id", "worker_id", "session_id", "state", "instruction", "scope"), nil
	}
	if str(t, "state") != "accepted" || t["cancel_requested"] == true || str(t, "claim_id") != "" {
		return nil, notReady
	}
	n, err := c.inFlight(str(w, "worker_id"))
	if err != nil {
		return nil, err
	}
	if n != 0 {
		return nil, conflict
	}
	t["claim_id"], t["session_id"], t["membership_epoch"], t["state"], t["queued"] = randomCollabID(), w["session_id"], w["membership_epoch"], "running", false
	if err := collabSave(c.tx, tasks, key, t); err != nil {
		return nil, err
	}
	if err := c.saveSpace("running"); err != nil {
		return nil, err
	}
	return publicFields(t, "claim_id", "task_id", "worker_id", "session_id", "state", "instruction", "scope"), nil
}

func (c *collabCall) cooperativeReport(seq int64, kind string, data Object) (Object, error) {
	if str(c.auth, "attach_mode") != "cooperative" {
		return nil, forbidden
	}
	e := obj(data, "evidence")
	for key := range e {
		if key != "state" {
			return nil, forbidden
		}
	}
	stream := "task:" + c.p["task"]
	var previous int64
	if err := c.tx.QueryRow("SELECT COALESCE(MAX(seq),0) FROM collab_event WHERE stream=?", stream).Scan(&previous); err != nil {
		return nil, err
	}
	if seq <= previous {
		return c.event(stream, kind, c.p["space"], seq, data)
	}
	if terminal(str(c.task, "state")) {
		if kind != "result" {
			return nil, conflict
		}
		var prior string
		err := c.tx.QueryRow("SELECT data FROM collab_event WHERE stream=? AND kind='result'", stream).Scan(&prior)
		if err == nil && prior == string(jsonBytes(data)) {
			return Object{"last_seq": previous}, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		return nil, resultConflict
	}
	if str(c.task, "state") != "running" {
		return nil, conflict
	}
	if kind == "result" && !enum("succeeded", "failed", "cancelled")(e["state"]) {
		return nil, invalid
	}
	out, err := c.event(stream, kind, c.p["space"], seq, data)
	if err != nil {
		return nil, err
	}
	if kind == "result" {
		c.task["state"], c.task["completion_basis"], c.task["result_received"] = e["state"], "self_report", true
		if err := collabSave(c.tx, tasks, c.p["task"], c.task); err != nil {
			return nil, err
		}
		if err := c.releaseTask(c.task); err != nil {
			return nil, err
		}
		if _, err := c.notice("result_available", Object{"task_id": c.p["task"], "delivery_state": "queued"}); err != nil {
			return nil, err
		}
	}
	if kind == "blocked" && str(c.space, "state") != "unknown" {
		return out, c.saveSpace("waiting_user")
	}
	return out, nil
}

func (c *collabCall) cooperativeAck() (Object, error) {
	if str(c.auth, "attach_mode") != "cooperative" {
		return nil, forbidden
	}
	worker, err := c.worker()
	if err != nil {
		return nil, err
	}
	if !enum("attached", "detaching")(worker["state"]) {
		return nil, notReady
	}
	item := c.p["item"]
	var exists bool
	if err := c.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_event WHERE space_id=? AND kind='reply'
  AND json_extract(data,'$.work_id')=? AND json_extract(data,'$.worker_id')=?
  AND json_extract(data,'$.target_role')='worker')`, c.p["space"], item, worker["worker_id"]).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, forbidden
	}
	data := Object{"work_id": item, "worker_id": worker["worker_id"], "delivery_state": "delivered", "delivery_basis": "cooperative_ack"}
	if _, err := c.event("delivery:"+item, "delivery_receipt", c.p["space"], 1, data); err != nil {
		return nil, err
	}
	return Object{"work_id": item, "state": "acknowledged"}, nil
}
