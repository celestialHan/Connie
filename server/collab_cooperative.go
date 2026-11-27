package server

import (
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const cooperative = "cooperative"
const maxCooperativeInboxItem = collabPageBytes - 4096

var (
	logicalSession        = regexp.MustCompile(`^cs_[A-Za-z0-9_-]{1,80}$`)
	invalidDisplayName    = &responseError{400, "invalid_display_name", "invalid session display name"}
	bindingConflict       = &responseError{409, "binding_conflict", "session already has a different binding"}
	capabilityUnavailable = &responseError{409, "capability_unavailable", "member does not support this operation"}
)

func normalizedDisplayName(v any) (string, bool) {
	s, ok := v.(string)
	if !ok || !utf8.ValidString(s) {
		return "", false
	}
	s = strings.Trim(normalizeNFC(s), " ")
	if len(s) > 256 || utf8.RuneCountInString(s) > 64 || s == "" {
		return "", false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) && !strings.ContainsRune(" -_.·()", r) {
			return "", false
		}
	}
	return s, true
}

func (c *collabCall) checkCooperativeToken(auth Object, allowDetached bool) error {
	w, err := collabGet(c.tx, workers, str(auth, "subject"))
	if err != nil && err != notFound {
		return err
	}
	if str(w, "attach_mode") != cooperative || w["space_id"] != auth["space_id"] ||
		w["session_id"] != auth["session_id"] || w["registration_grant"] != auth["grant_id"] ||
		num(w, "membership_epoch") != num(auth, "membership_epoch") {
		return forbidden
	}
	if str(w, "state") == "detached" && !allowDetached {
		return forbidden
	}
	return nil
}

func (c *collabCall) cooperativeRegistration() (Object, error) {
	b := c.body
	if !shape(b, map[string]rule{"request_id": id, "session_id": id, "cwd": collabPath, "display_name": text, "registration_hash": hash}, nil) ||
		!logicalSession.MatchString(str(b, "session_id")) {
		return nil, invalid
	}
	if !enum("awaiting_attach", "ready", "running", "waiting_user", "unknown")(c.space["state"]) {
		return nil, notReady
	}
	session := str(b, "session_id")
	key := collabWorkerSubject(str(c.auth, "daemon_id"), str(c.auth, "owner_id"), session, c.p["space"])
	old, err := collabGet(c.tx, workers, key)
	if err != nil && err != notFound {
		return nil, err
	}
	if old != nil && old["attach_mode"] != cooperative {
		return nil, bindingConflict
	}
	grant := collabDigest([]byte(c.secret))
	if str(old, "state") == "attached" {
		if old["cwd"] != b["cwd"] || normalizeNFC(str(old, "display_name")) != b["display_name"] ||
			old["registration_hash"] != b["registration_hash"] || old["registration_grant"] != grant {
			return nil, bindingConflict
		}
		return c.registrationView(old)
	}
	var epoch int64
	var active int
	err = c.tx.QueryRow(`SELECT COALESCE(MAX(json_extract(data,'$.membership_epoch')),0),
 COALESCE(SUM(json_extract(data,'$.state')!='detached'),0) FROM collab_worker
 WHERE json_extract(data,'$.daemon_id')=? AND json_extract(data,'$.tool')='codex' AND json_extract(data,'$.session_id')=?`,
		c.auth["daemon_id"], session).Scan(&epoch, &active)
	if err != nil {
		return nil, err
	}
	if active != 0 {
		return nil, bindingConflict
	}
	var reused bool
	if err := c.tx.QueryRow("SELECT EXISTS(SELECT 1 FROM collab_retained_registration WHERE daemon_id=? AND session_id=? AND registration_hash=?)",
		c.auth["daemon_id"], session, b["registration_hash"]).Scan(&reused); err != nil {
		return nil, err
	}
	if reused {
		return nil, forbidden
	}
	if _, err := c.tx.Exec("INSERT INTO collab_retained_registration VALUES(?,?,?)", c.auth["daemon_id"], session, b["registration_hash"]); err != nil {
		return nil, err
	}
	w := Object{"worker_id": key, "space_id": c.p["space"], "daemon_id": c.auth["daemon_id"], "session_id": session,
		"tool": "codex", "cwd": b["cwd"], "display_name": b["display_name"], "attach_mode": cooperative, "membership_epoch": epoch + 1,
		"state": "attached", "identity_source": "local_registration", "registration_hash": b["registration_hash"], "registration_grant": grant,
		"last_seen_at": c.now, "execution_eligible": within(str(b, "cwd"), obj(c.space, "scope")),
		"capabilities": Object{"bind_existing": false, "input_busy": false, "exclusive_turn": false, "steer_supported": false, "self_pull": true, "self_report": true}}
	if err := collabSave(c.tx, workers, key, w); err != nil {
		return nil, err
	}
	if str(c.space, "state") == "awaiting_attach" {
		if err := c.saveSpace("ready"); err != nil {
			return nil, err
		}
		prior, err := c.latestRouterClaim(c.p["space"])
		if err != nil {
			return nil, err
		}
		var pendingWake bool
		if err := c.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_event
   WHERE space_id=? AND kind='wake' AND COALESCE(json_extract(data,'$.notification_only'),0)=0
   AND COALESCE(json_extract(data,'$.previous_claim_id'),'')=?
   AND NOT EXISTS(SELECT 1 FROM collab_claim WHERE json_extract(collab_claim.data,'$.work_id')=json_extract(collab_event.data,'$.work_id')))`,
			c.p["space"], str(prior, "claim_id")).Scan(&pendingWake); err != nil {
			return nil, err
		}
		if !pendingWake && (prior == nil || prior["state"] == "completed") {
			work := Object{"scope": c.space["scope"]}
			if prior != nil {
				work["previous_claim_id"] = prior["claim_id"]
				if prior["session_id"] != nil {
					work["session_id"] = prior["session_id"]
				}
			}
			if _, err := c.notice("wake", work); err != nil {
				return nil, err
			}
		}
	}
	return c.registrationView(w)
}

func (c *collabCall) registrationView(w Object) (Object, error) {
	out := publicFields(w, "worker_id", "space_id", "session_id", "cwd", "display_name", "attach_mode", "membership_epoch", "state", "execution_eligible", "identity_source", "capabilities")
	out["display_name"] = normalizeNFC(str(w, "display_name"))
	out["router_state"] = "unavailable"
	cl, err := c.latestRouterClaim(c.p["space"])
	if err != nil {
		return nil, err
	}
	if cl["state"] == "started" {
		out["router_state"] = "available"
	}
	return out, nil
}

func (c *collabCall) cooperativeCredential(auth Object) error {
	b := c.body
	if !shape(b, map[string]rule{"request_id": id, "role": enum("worker"), "space_id": id, "session_id": id,
		"attach_mode": enum(cooperative), "membership_epoch": integer(1, 1<<62), "registration_hash": hash},
		map[string]rule{"task_id": id, "claim_id": id}) {
		return invalid
	}
	w, err := c.daemonMembership(b)
	if err != nil {
		return err
	}
	auth["subject"], auth["session_id"], auth["attach_mode"], auth["membership_epoch"] = w["worker_id"], w["session_id"], cooperative, w["membership_epoch"]
	auth["commands"] = []string{"spaces/:space", "spaces/:space/workers/:worker/inbox", "spaces/:space/workers/:worker/inbox/:item/ack",
		"spaces/:space/workers/:worker/claims", "spaces/:space/questions", "spaces/:space/workers/:worker/detach"}
	if tid := str(b, "task_id"); tid != "" {
		t, err := collabGet(c.tx, tasks, tid)
		if err != nil {
			return err
		}
		if t["worker_id"] != w["worker_id"] || t["space_id"] != w["space_id"] || t["execution_mode"] != cooperative ||
			num(t, "membership_epoch") != num(w, "membership_epoch") || str(t, "claim_id") == "" || t["claim_id"] != b["claim_id"] {
			return forbidden
		}
		auth["task_id"], auth["claim_id"], auth["scope"] = tid, t["claim_id"], t["scope"]
		auth["commands"] = []string{"spaces/:space/tasks/:task/reports", "spaces/:space/tasks/:task/artifacts", "spaces/:space/tasks/:task/artifacts/:artifact"}
	} else if has(b, "claim_id") || w["state"] == "detached" {
		return forbidden
	}
	return nil
}

func (c *collabCall) daemonMembership(b Object) (Object, error) {
	key := collabWorkerSubject(str(c.auth, "daemon_id"), str(c.auth, "owner_id"), str(b, "session_id"), str(b, "space_id"))
	w, err := collabGet(c.tx, workers, key)
	if err != nil && err != notFound {
		return nil, err
	}
	if w["attach_mode"] != cooperative || w["registration_hash"] != b["registration_hash"] ||
		w["registration_grant"] != collabDigest([]byte(c.secret)) || num(w, "membership_epoch") != num(b, "membership_epoch") {
		return nil, forbidden
	}
	return w, nil
}

func (c *collabCall) cooperativePrepare() (Object, error) {
	b := c.body
	if !shape(b, map[string]rule{"request_id": id, "session_id": id, "membership_epoch": integer(1, 1<<62), "registration_hash": hash},
		map[string]rule{"cwd": collabPath}) {
		return nil, invalid
	}
	bcopy := publicFields(b, "session_id", "membership_epoch", "registration_hash")
	bcopy["space_id"] = c.p["space"]
	w, err := c.daemonMembership(bcopy)
	if err != nil {
		return nil, err
	}
	if c.task == nil {
		return c.registrationView(w)
	}
	t := c.task
	if (w["state"] != "attached" && !(w["state"] == "detaching" && str(t, "claim_id") != "")) || t["worker_id"] != w["worker_id"] || t["execution_mode"] != cooperative ||
		num(t, "membership_epoch") != num(w, "membership_epoch") {
		return nil, forbidden
	}
	if !has(b, "cwd") {
		return Object{"scope": t["scope"], "grant": c.auth["scope"], "cwd": w["cwd"]}, nil
	}
	if b["cwd"] != w["cwd"] || !within(str(w, "cwd"), obj(t, "scope")) ||
		!narrower(obj(t, "scope"), obj(c.space, "scope")) {
		return nil, forbidden
	}
	t["execution_checked_until"] = c.now + 60_000
	return Object{"state": "verified"}, collabSave(c.tx, tasks, c.p["task"], t)
}

// Both the member inbox and user log project the durable ACK onto the original delivery.
const cooperativeDeliveryData = `CASE WHEN e.kind='reply'
 AND json_extract(e.data,'$.cooperative_worker_id') IS NOT NULL
 AND EXISTS (SELECT 1 FROM collab_event ack WHERE ack.stream='cooperative-ack:'||e.stream
     AND ack.seq=1 AND ack.kind='read' AND ack.space_id=e.space_id
     AND json_extract(ack.data,'$.item_id')=json_extract(e.data,'$.work_id'))
 THEN json_set(e.data,'$.delivery_state','read') ELSE e.data END`

func (c *collabCall) cooperativeMemberOperation() (Object, error) {
	if c.auth["attach_mode"] != cooperative {
		return nil, forbidden
	}
	w, err := c.worker()
	if err != nil {
		return nil, err
	}
	switch c.route.path {
	case "spaces/:space/workers/:worker/inbox":
		items, err := collabRows(c.tx, `SELECT json_object('cursor',cursor,'kind',kind,'data',json(`+cooperativeDeliveryData+`))
   FROM collab_event AS e WHERE space_id=? AND cursor>? AND
   json_extract(data,'$.cooperative_worker_id')=? AND json_extract(data,'$.membership_epoch')=?
   ORDER BY cursor LIMIT 51`, c.p["space"], c.after, w["worker_id"], num(w, "membership_epoch"))
		if err != nil {
			return nil, err
		}
		page := []Object{}
		cursor := c.after
		budget := collabPageBytes - 1024
		for _, item := range items {
			budget -= len(jsonBytes(item)) + 1
			if len(page) == 50 || budget < 0 {
				break
			}
			page = append(page, item)
			cursor = num(item, "cursor")
		}
		return Object{"items": page, "cursor": cursor, "has_more": len(items) > len(page)}, nil
	case "spaces/:space/workers/:worker/inbox/:item/ack":
		if !shape(c.body, map[string]rule{"request_id": id}, nil) {
			return nil, invalid
		}
		var item string
		err := c.tx.QueryRow(`SELECT stream FROM collab_event WHERE space_id=? AND json_extract(data,'$.work_id')=?
   AND json_extract(data,'$.cooperative_worker_id')=? AND json_extract(data,'$.membership_epoch')=?`,
			c.p["space"], c.p["item"], w["worker_id"], num(w, "membership_epoch")).Scan(&item)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, forbidden
		}
		if err != nil {
			return nil, err
		}
		_, err = c.event("cooperative-ack:"+item, "read", c.p["space"], 1, Object{"item_id": c.p["item"]})
		return Object{"state": "read", "item_id": c.p["item"]}, err
	}
	return c.cooperativeClaim(w)
}

func (c *collabCall) cooperativeClaim(w Object) (Object, error) {
	if !shape(c.body, map[string]rule{"request_id": id, "task_id": id}, nil) {
		return nil, invalid
	}
	tid := str(c.body, "task_id")
	t, err := collabGet(c.tx, tasks, tid)
	if err != nil {
		return nil, err
	}
	if t["worker_id"] != w["worker_id"] || t["space_id"] != w["space_id"] || t["execution_mode"] != cooperative ||
		num(t, "membership_epoch") != num(w, "membership_epoch") {
		return nil, forbidden
	}
	if w["state"] != "attached" || terminal(str(t, "state")) {
		return nil, notReady
	}
	if key := str(t, "claim_id"); key != "" {
		return publicFields(t, "task_id", "claim_id", "session_id", "state", "execution_mode", "membership_epoch", "instruction", "scope", "cancel_requested"), nil
	}
	if t["state"] != "accepted" || t["cancel_requested"] == true || !has(t, "execution_checked_until") || num(t, "execution_checked_until") <= c.now ||
		!dispatchableSpace(c.space["state"]) {
		return nil, notReady
	}
	n, err := c.inFlight(str(w, "worker_id"))
	if err != nil {
		return nil, err
	}
	if n != 0 {
		return nil, conflict
	}
	key := randomCollabID()
	t["claim_id"], t["state"], t["queued"], t["session_id"] = key, "running", false, w["session_id"]
	delete(t, "execution_checked_until")
	cl := Object{"claim_id": key, "kind": "task", "state": "started", "execution_mode": cooperative,
		"daemon_id": w["daemon_id"], "space_id": w["space_id"], "worker_id": w["worker_id"], "membership_epoch": w["membership_epoch"], "task_id": tid}
	if err := collabSave(c.tx, claims, key, cl); err != nil {
		return nil, err
	}
	if err := collabSave(c.tx, tasks, tid, t); err != nil {
		return nil, err
	}
	return publicFields(t, "task_id", "claim_id", "session_id", "state", "execution_mode", "membership_epoch", "instruction", "scope", "cancel_requested"), nil
}

func (c *collabCall) validateSelfReport(e Object) bool {
	t := c.task
	return shape(e, map[string]rule{"source": enum("self_report"), "task_id": id, "claim_id": id, "session_id": id,
		"membership_epoch": integer(1, 1<<62), "state": enum("succeeded", "failed", "cancelled"), "work_finished": func(v any) bool { return v == true }}, nil) &&
		e["task_id"] == t["task_id"] && e["claim_id"] == t["claim_id"] && e["session_id"] == t["session_id"] &&
		num(e, "membership_epoch") == num(t, "membership_epoch")
}

func (c *collabCall) finishCooperative(e Object) error {
	t := c.task
	cl, err := collabGet(c.tx, claims, str(t, "claim_id"))
	if err != nil {
		return err
	}
	cl["state"] = "completed"
	if err := collabSave(c.tx, claims, str(t, "claim_id"), cl); err != nil {
		return err
	}
	t["state"], t["completion_basis"], t["self_reported_finished"] = e["state"], "self_report", true
	return nil
}

func (c *collabCall) cancelCooperative(t Object, reason any) (Object, error) {
	t["cancel_requested"] = true
	if str(t, "claim_id") == "" {
		t["state"], t["queued"], t["revoked_before_start"] = "cancelled", false, true
	}
	if err := collabSave(c.tx, tasks, str(t, "task_id"), t); err != nil {
		return nil, err
	}
	return c.notice("cancel", Object{"task_id": t["task_id"], "reason": reason, "state": t["state"],
		"cooperative_worker_id": t["worker_id"], "membership_epoch": t["membership_epoch"]})
}

func (c *collabCall) cancelCooperativeQueue(w Object) error {
	items, err := collabRows(c.tx, `SELECT data FROM collab_task WHERE json_extract(data,'$.worker_id')=?
 AND json_extract(data,'$.execution_mode')='cooperative' AND json_extract(data,'$.state')='accepted'
 AND json_extract(data,'$.claim_id')=''`, w["worker_id"])
	if err != nil {
		return err
	}
	for _, t := range items {
		if _, err := c.cancelCooperative(t, "member detached"); err != nil {
			return err
		}
		if _, err := c.notice("result_available", Object{"task_id": t["task_id"], "state": "cancelled", "delivery_state": "queued"}); err != nil {
			return err
		}
	}
	return nil
}
