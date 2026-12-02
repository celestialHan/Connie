package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const collabTTL = 30 * time.Minute

func collabDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func collabSecret(secret string, fields ...string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(jsonBytes(fields))
	return hex.EncodeToString(mac.Sum(nil))
}

func collabPath(v any) bool {
	s, ok := v.(string)
	return ok && filepath.IsAbs(s) && !strings.ContainsRune(s, 0)
}

func collabScope(v any) bool {
	return shape(v, map[string]rule{"directories": array(collabPath), "actions": array(id)}, nil) &&
		len(list(v.(Object), "directories")) > 0 && len(list(v.(Object), "actions")) > 0
}

func within(dir string, scope Object) bool {
	if !collabPath(dir) {
		return false
	}
	for _, root := range list(scope, "directories") {
		rel, err := filepath.Rel(root.(string), dir)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func narrower(scope, grant Object) bool {
	for _, dir := range list(scope, "directories") {
		if !within(dir.(string), grant) {
			return false
		}
	}
	for _, action := range list(scope, "actions") {
		if !slices.Contains(list(grant, "actions"), action) {
			return false
		}
	}
	return true
}

func collabRegistration(v any) bool {
	return shape(v, map[string]rule{"bearer_hash": hash, "role": enum("user", "daemon"), "subject": id}, map[string]rule{
		"daemon_id": id, "owner_id": id, "scope": collabScope, "expires_at": integer(1, 1<<62), "bearer_segments": integer(1, 1<<31),
	}) && (str(v.(Object), "role") == "user" || id(v.(Object)["daemon_id"]) && id(v.(Object)["owner_id"]) && collabScope(v.(Object)["scope"]))
}

func (c *collabCall) authenticate() error {
	key := collabDigest([]byte(c.secret))
	c.auth = c.s.config.collab[key]
	if c.auth == nil {
		var err error
		c.auth, err = collabGet(c.tx, tokens, key)
		if err == notFound {
			return forbidden
		}
		if err != nil {
			return err
		}
		grant := c.s.config.collab[str(c.auth, "grant_id")]
		if grant == nil || str(grant, "role") != "daemon" || (has(grant, "expires_at") && num(grant, "expires_at") <= c.now) ||
			str(grant, "daemon_id") != str(c.auth, "daemon_id") || str(grant, "owner_id") != str(c.auth, "owner_id") || str(grant, "subject") != str(c.auth, "controller") ||
			!narrower(obj(c.auth, "scope"), obj(grant, "scope")) {
			return forbidden
		}
	}
	if has(c.auth, "expires_at") && num(c.auth, "expires_at") <= c.now ||
		str(c.auth, "role") == "worker" && str(c.auth, "server_epoch") != c.s.serverEpoch {
		if c.auth["attach_mode"] == cooperative {
			return staleCooperativeCredential
		}
		return forbidden
	}
	if c.auth["attach_mode"] == cooperative {
		return c.checkCooperativeToken(c.auth, c.route.path == "spaces/:space/workers/:worker/detach" ||
			(c.route.path == "spaces/:space/tasks/:task/reports" && str(c.auth, "task_id") != ""))
	}
	if c.auth["attach_mode"] == "controlled" {
		return c.checkControlledToken(c.auth, c.route.path == "spaces/:space/attachments")
	}
	if str(c.auth, "role") == "router" {
		return c.verifyRouter(c.auth, false)
	}
	return nil
}

// Legacy member and task records without an epoch belong to the first binding.
func controlledEpoch(record Object) int64 {
	if !has(record, "membership_epoch") {
		return 1
	}
	return num(record, "membership_epoch")
}

func (c *collabCall) checkControlledToken(auth Object, allowAttach bool) error {
	w, err := collabGet(c.tx, workers, str(auth, "subject"))
	epoch := num(auth, "membership_epoch")
	if err == notFound && epoch == 1 {
		return nil
	}
	if err != nil {
		if err == notFound {
			return forbidden
		}
		return err
	}
	if w["attach_mode"] == cooperative {
		return forbidden
	}
	current := controlledEpoch(w)
	if w["state"] == "detached" && allowAttach && str(auth, "task_id") == "" {
		current++
	}
	if current != epoch {
		return forbidden
	}
	return nil
}

// Router credentials follow a single current claim and its authorization epoch.
func (c *collabCall) authorizedRouterClaim(auth Object, allowRecovery bool) (Object, error) {
	space, err := collabGet(c.tx, spaces, str(auth, "space_id"))
	if err == notFound {
		return nil, forbidden
	}
	if err != nil {
		return nil, err
	}
	if str(space, "owner_id") != str(auth, "owner_id") || str(space, "daemon_id") != str(auth, "daemon_id") {
		return nil, forbidden
	}
	claim, err := c.latestRouterClaim(str(space, "space_id"))
	if err != nil {
		return nil, err
	}
	if claim == nil || claim["rewake_required"] == true || str(claim, "claim_id") != str(auth, "claim_id") ||
		!claimController(claim, auth, str(auth, "grant_id")) {
		return nil, forbidden
	}
	active := enum("awaiting_attach", "ready", "running", "waiting_user")(space["state"]) &&
		enum("claimed", "started")(claim["state"])
	// The owner Daemon may provision a credential in the new host's
	// environment. Requests made with it still require an active claim.
	recovering := allowRecovery && str(space, "state") != "finished" &&
		str(claim, "state") == "unknown" && id(claim["session_id"])
	if active || recovering {
		return claim, nil
	}
	return nil, forbidden
}

func routerEpoch(record Object) int64 {
	if !has(record, "router_epoch") {
		return 0
	}
	return num(record, "router_epoch")
}

func (c *collabCall) verifyRouter(auth Object, allowRecovery bool) error {
	claim, err := c.authorizedRouterClaim(auth, allowRecovery)
	if err != nil {
		return err
	}
	if routerEpoch(auth) != routerEpoch(claim) ||
		str(auth, "session_id") != "" && str(auth, "session_id") != str(claim, "session_id") {
		return forbidden
	}
	return nil
}

func claimController(claim, auth Object, grant string) bool {
	controller := str(auth, "subject")
	if str(auth, "role") == "router" || str(auth, "role") == "worker" {
		controller = str(auth, "controller")
	}
	return str(claim, "daemon_id") == str(auth, "daemon_id") && str(claim, "controller") == controller &&
		(str(claim, "owner_id") == "" || str(claim, "owner_id") == str(auth, "owner_id")) &&
		(str(claim, "controller_grant") == "" || str(claim, "controller_grant") == grant)
}

func (c *collabCall) controlsClaim(claim Object) bool {
	return claimController(claim, c.auth, collabDigest([]byte(c.secret)))
}

func publicClaim(claim Object) Object {
	if str(claim, "host_mode") == "" {
		claim["host_mode"] = "unknown"
	}
	delete(claim, "controller_grant")
	delete(claim, "rewake_required")
	return claim
}

func (c *collabCall) authorizePath() error {
	role, space := str(c.auth, "role"), c.p["space"]
	if v := c.p["daemon"]; v != "" && v != str(c.auth, "daemon_id") {
		return forbidden
	}
	if space == "" {
		if role == "worker" && c.route.path == "spaces" && str(c.auth, "create_request") == "" {
			return forbidden
		}
		return nil
	}
	if role == "user" {
		return c.authorizeUserSpace(space)
	}
	if role != "daemon" && space != str(c.auth, "space_id") {
		return forbidden
	}
	var err error
	if role == "daemon" && c.route.path == cooperativeMembershipRoute {
		// A former member may need to verify detachment before re-registering.
		c.space, err = collabRecord(c.tx, spaces, space)
	} else {
		c.space, err = collabGet(c.tx, spaces, space)
	}
	if err != nil {
		return err
	}
	if str(c.space, "daemon_id") != str(c.auth, "daemon_id") {
		return forbidden
	}
	if role == "daemon" && (c.space["owner_id"] != c.auth["owner_id"] || !narrower(obj(c.space, "scope"), obj(c.auth, "scope"))) {
		return forbidden
	}
	if key := c.p["task"]; key != "" {
		if bound := str(c.auth, "task_id"); bound != "" && bound != key {
			return forbidden
		}
		c.task, err = collabGet(c.tx, tasks, key)
		if err != nil {
			return err
		}
		if str(c.task, "space_id") != space || role == "worker" && str(c.task, "worker_id") != str(c.auth, "subject") {
			return forbidden
		}
		if role == "worker" && terminal(str(c.task, "state")) && c.route.path != "spaces/:space/tasks/:task/reports" {
			return forbidden
		}
	} else if str(c.auth, "task_id") != "" && !workerInboxOperation(c.route.path) {
		return forbidden
	}
	if key := c.p["worker"]; role == "worker" && key != "" && key != str(c.auth, "subject") {
		return forbidden
	}
	if role == "daemon" {
		return nil
	}
	commands := list(c.auth, "commands")
	if !slices.Contains(commands, any(c.route.path)) {
		return forbidden
	}
	return nil
}

func (c *collabCall) execute() (Object, error) {
	// Inbox ACKs are idempotent by event stream. Check item scope before
	// acknowledging every request, including retries with a different grant.
	if c.body == nil || c.route.path == cooperativeMembershipRoute ||
		c.route.path == workerInboxAckRoute || c.route.path == routerInboxAckRoute {
		return c.apply()
	}
	nameRequest := has(c.body, "display_name") && (c.route.path == "spaces/:space/cooperative-registrations" || c.route.path == "spaces/:space/attachments")
	if nameRequest {
		name, ok := NormalizeDisplayName(c.body["display_name"])
		if !ok {
			return nil, invalidDisplayName
		}
		c.body["display_name"] = name
	}
	if c.route.path == "spaces" && str(c.auth, "role") == "user" &&
		!shape(c.body, map[string]rule{"request_id": id, "goal": text}, nil) {
		return nil, invalid
	}
	req := str(c.body, "request_id")
	if c.route.path == "spawns/:spawn/consume" {
		sp, err := collabGet(c.tx, spawns, c.p["spawn"])
		if err != nil {
			return nil, err
		}
		if err := c.checkSpawnTicket(sp); err != nil {
			return nil, err
		}
	}
	if c.route.path == "spaces" && str(c.auth, "role") == "worker" && req != str(c.auth, "create_request") {
		return nil, forbidden
	}
	subject := []string{str(c.auth, "role"), str(c.auth, "subject"), str(c.auth, "daemon_id")}
	if c.auth["attach_mode"] == cooperative {
		subject = append(subject, fmt.Sprint(c.auth["membership_epoch"]))
		if str(c.auth, "task_id") != "" {
			subject = append(subject, str(c.auth, "task_id"), str(c.auth, "claim_id"))
		}
	}
	if c.auth["attach_mode"] == "controlled" && num(c.auth, "membership_epoch") > 1 {
		subject = append(subject, fmt.Sprint(c.auth["membership_epoch"]))
	}
	if str(c.auth, "role") == "daemon" {
		subject = append(subject, collabDigest([]byte(c.secret)))
	}
	if c.route.path == "spawns/:spawn/consume" {
		subject = append(subject, str(c.body, "daemon_instance_id"))
	}
	key := collabDigest(jsonBytes(subject))
	op := string(jsonBytes([]any{c.route.path, c.p}))
	sum := collabDigest(jsonBytes(c.body))
	var old, raw string
	err := c.tx.QueryRow("SELECT hash,response FROM collab_request WHERE subject=? AND operation=? AND request_id=?", key, op, req).Scan(&old, &raw)
	if err == nil {
		out, err := collabObject([]byte(raw))
		if err != nil {
			return nil, err
		}
		if old != sum && nameRequest {
			// Match requests stored before the name was normalized for hashing.
			legacyName := str(out, "display_name")
			if legacyName != "" && normalizeNFC(legacyName) == c.body["display_name"] {
				normalized := c.body["display_name"]
				c.body["display_name"] = legacyName
				sum = collabDigest(jsonBytes(c.body))
				c.body["display_name"] = normalized
			}
		}
		if old != sum {
			if c.auth["attach_mode"] == cooperative || c.route.path == "spaces/:space/cooperative-registrations" {
				return nil, requestConflict
			}
			return nil, conflict
		}
		if c.route.path == "spaces/:space/cooperative-registrations" {
			w, err := collabGet(c.tx, workers, str(out, "worker_id"))
			if err != nil {
				return nil, err
			}
			if num(w, "membership_epoch") != num(out, "membership_epoch") || w["state"] != "attached" {
				return nil, forbidden
			}
			return c.registrationView(w)
		}
		if c.route.path == "spaces/:space/workers/:worker/detach" && c.auth["attach_mode"] == cooperative {
			w, err := c.worker()
			if err != nil {
				return nil, err
			}
			return publicFields(w, "worker_id", "state", "membership_epoch"), nil
		}
		if c.route.path == "tokens" {
			return c.deliverToken(out)
		}
		if c.route.path == "spawns/:spawn/consume" {
			sp, err := collabGet(c.tx, spawns, c.p["spawn"])
			if err != nil {
				return nil, err
			}
			return spawnGrant(sp, false), nil
		}
		if c.route.path == "approvals/:spawn" {
			sp, err := collabGet(c.tx, spawns, c.p["spawn"])
			if err != nil {
				return nil, err
			}
			space, err := collabGet(c.tx, spaces, str(sp, "space_id"))
			if err != nil {
				return nil, err
			}
			if str(space, "owner_id") != str(c.auth, "subject") {
				return nil, forbidden
			}
			return c.publicSpawn(sp), nil
		}
		if c.route.path == "claims" {
			if err := c.checkTaskClaimStart(out); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	out, err := c.apply()
	if err != nil {
		return nil, err
	}
	_, err = c.tx.Exec("INSERT INTO collab_request VALUES(?,?,?,?,?,?)", key, op, req, sum, c.route.status, jsonBytes(out))
	if err == nil && c.route.path == "tokens" {
		return c.deliverToken(out)
	}
	return out, err
}

// The request record stores only the nonce. The authenticated controller can
// replay delivery without keeping a recoverable bearer in SQLite.
func (c *collabCall) deliverToken(out Object) (Object, error) {
	value := collabSecret(c.secret, "token", str(out, "nonce"))
	record, err := collabGet(c.tx, tokens, collabDigest([]byte(value)))
	if err != nil {
		return nil, err
	}
	if num(record, "expires_at") <= c.now || str(record, "role") == "worker" && str(record, "server_epoch") != c.s.serverEpoch {
		return nil, forbidden
	}
	if record["attach_mode"] == cooperative {
		if err := c.checkCooperativeToken(record, str(record, "task_id") != ""); err != nil {
			return nil, err
		}
	}
	if record["attach_mode"] == "controlled" {
		if err := c.checkControlledToken(record, true); err != nil {
			return nil, err
		}
	}
	if str(record, "role") == "router" {
		if err := c.verifyRouter(record, record["router_recovery"] == true); err != nil {
			return nil, err
		}
	}
	delete(out, "nonce")
	out["token"] = value
	return out, nil
}

func (c *collabCall) issue() (Object, error) {
	b := c.body
	for _, field := range []string{"subject", "commands", "grant_id", "owner_id", "expires_at"} {
		if has(b, field) {
			return nil, forbidden
		}
	}
	role, space, session := str(b, "role"), str(b, "space_id"), str(b, "session_id")
	if has(b, "router_recovery") && (role != "router" || b["router_recovery"] != true) {
		return nil, invalid
	}
	daemon, owner := str(c.auth, "daemon_id"), str(c.auth, "owner_id")
	auth := Object{"role": role, "daemon_id": daemon, "owner_id": owner, "space_id": space,
		"grant_id": collabDigest([]byte(c.secret)), "controller": c.auth["subject"], "expires_at": c.now + collabTTL.Milliseconds()}
	if role == "worker" {
		auth["server_epoch"] = c.s.serverEpoch
	}
	switch {
	case has(b, "attach_mode") && b["attach_mode"] != cooperative:
		return nil, invalid
	case role == "worker" && space == "":
		if !id(session) || !id(b["create_request"]) || !collabScope(b["scope"]) {
			return nil, invalid
		}
		scope := obj(b, "scope")
		if !narrower(scope, obj(c.auth, "scope")) || !within(str(b, "cwd"), scope) {
			return nil, forbidden
		}
		auth["scope"], auth["create_request"], auth["cwd"], auth["session_id"] = scope, b["create_request"], filepath.Clean(str(b, "cwd")), session
		auth["subject"] = collabWorkerSubject(daemon, owner, session, "")
	case role == "worker" || role == "router":
		s, err := collabGet(c.tx, spaces, space)
		if err != nil {
			return nil, err
		}
		if str(s, "daemon_id") != daemon || str(s, "owner_id") != owner || !narrower(obj(s, "scope"), obj(c.auth, "scope")) {
			return nil, forbidden
		}
		if has(b, "scope") {
			return nil, forbidden
		}
		auth["scope"] = s["scope"]
		if b["attach_mode"] == cooperative {
			if role != "worker" {
				return nil, forbidden
			}
			if err := c.cooperativeCredential(auth); err != nil {
				return nil, err
			}
			break
		}
		if role == "worker" {
			if !id(session) || !within(str(b, "cwd"), obj(s, "scope")) || (!hash(b["attach_proof_hash"]) && (str(b, "task_id") == "" || has(b, "attach_proof_hash"))) {
				return nil, forbidden
			}
			auth["subject"] = collabWorkerSubject(daemon, owner, session, space)
			w, err := collabGet(c.tx, workers, str(auth, "subject"))
			if err != nil && err != notFound {
				return nil, err
			}
			if w["attach_mode"] == cooperative {
				return nil, forbidden
			}
			epoch := controlledEpoch(w)
			if w["state"] == "detached" && str(b, "task_id") == "" {
				epoch++
			}
			if has(b, "membership_epoch") && num(b, "membership_epoch") != epoch {
				return nil, forbidden
			}
			auth["attach_mode"], auth["membership_epoch"] = "controlled", epoch
			auth["session_id"], auth["cwd"], auth["attach_proof_hash"] = session, filepath.Clean(str(b, "cwd")), b["attach_proof_hash"]
			name, err := c.safeCollabName(str(b, "session_name"))
			if err != nil {
				return nil, err
			}
			if name != "" {
				auth["session_name"] = name
			}
			if tid := str(b, "task_id"); tid != "" {
				task, err := collabGet(c.tx, tasks, tid)
				if err != nil {
					return nil, err
				}
				if controlledEpoch(task) != epoch || str(task, "space_id") != space || str(task, "worker_id") != str(auth, "subject") || str(task, "session_id") != session || str(task, "claim_id") == "" || str(task, "claim_id") != str(b, "claim_id") {
					return nil, forbidden
				}
				claim, err := collabGet(c.tx, claims, str(b, "claim_id"))
				if err != nil {
					return nil, err
				}
				if !c.controlsClaim(claim) {
					return nil, forbidden
				}
				// A daemon recovering a durable result can reuse the prior proof hash
				// for this exact task binding after the native Worker has exited.
				if !has(b, "attach_proof_hash") {
					var proof string
					err := c.tx.QueryRow(`SELECT json_extract(data,'$.attach_proof_hash') FROM collab_token
						WHERE json_extract(data,'$.task_id')=? AND json_extract(data,'$.claim_id')=?
						AND json_extract(data,'$.grant_id')=? AND json_extract(data,'$.cwd')=?
						AND json_extract(data,'$.attach_proof_hash') IS NOT NULL LIMIT 1`,
						tid, b["claim_id"], auth["grant_id"], auth["cwd"]).Scan(&proof)
					if err == sql.ErrNoRows {
						return nil, forbidden
					}
					if err != nil {
						return nil, err
					}
					auth["attach_proof_hash"] = proof
				}
				auth["task_id"], auth["claim_id"], auth["scope"] = tid, b["claim_id"], task["scope"]
			}
		} else {
			auth["subject"], auth["claim_id"] = space, b["claim_id"]
			recovery := b["router_recovery"] == true
			claim, err := c.authorizedRouterClaim(auth, recovery)
			if err != nil {
				return nil, err
			}
			if recovery {
				auth["router_recovery"] = true
			}
			if session := str(claim, "session_id"); session != "" {
				auth["session_id"] = session
			}
			if epoch := routerEpoch(claim); epoch != 0 {
				auth["router_epoch"] = epoch
			}
		}
	default:
		return nil, forbidden
	}
	if d := str(b, "daemon_id"); d != "" && d != daemon {
		return nil, forbidden
	}
	commands := []string{}
	for _, route := range collabRoutes {
		if !slices.Contains(strings.Fields(route.roles), role) {
			continue
		}
		if route.path == "spaces/:space/workers/:worker/claims" {
			continue
		}
		if workerInboxOperation(route.path) {
			if space != "" && auth["attach_mode"] == "controlled" {
				commands = append(commands, route.path)
			}
			continue
		}
		if route.path == "wake" || space == "" && route.path == "spaces" ||
			space != "" && strings.HasPrefix(route.path, "spaces/:space") &&
				(role != "worker" || (str(auth, "task_id") != "") == strings.Contains(route.path, ":task")) {
			commands = append(commands, route.path)
		}
	}
	if role == "worker" && str(auth, "task_id") != "" && !has(b, "attach_proof_hash") {
		commands = []string{"spaces/:space/tasks/:task/reports"}
	}
	if auth["attach_mode"] != cooperative {
		auth["commands"] = commands
	}
	nonce := randomCollabID()
	value := collabSecret(c.secret, "token", nonce)
	if err := collabSave(c.tx, tokens, collabDigest([]byte(value)), auth); err != nil {
		return nil, err
	}
	out := Object{"nonce": nonce, "expires_at": auth["expires_at"]}
	if auth["attach_mode"] == cooperative {
		out["server_epoch"] = c.s.serverEpoch
	}
	return out, nil
}

func collabWorkerSubject(daemon, owner, session, space string) string {
	return collabDigest(jsonBytes([]string{daemon, owner, session, space}))
}

func (c *collabCall) initiator() bool {
	return str(c.space, "initiator") == collabWorkerSubject(str(c.auth, "daemon_id"), str(c.auth, "owner_id"), str(c.auth, "session_id"), "")
}

func (c *collabCall) apply() (Object, error) {
	switch c.route.path {
	case "tokens":
		return c.issue()
	case "wake":
		return Object{"code": notReady.Code, "message": notReady.Message, "ws_wakeup": false, "http_fallback": true}, nil
	case "approvals", "approvals/:spawn", "spawns/:spawn/consume", "spaces/:space/spawns", "spaces/:space/spawns/:spawn":
		return c.spawn()
	case "daemons/:daemon/capabilities", "daemons/:daemon/work", "daemons/:daemon/receipts", "claims", "claims/:claim/events":
		return c.control()
	}
	if str(c.auth, "role") == "user" {
		return c.userSpaceOperation()
	}
	if c.route.path == "spaces" {
		return c.createSpace()
	}
	return c.spaceOperation()
}

func (c *collabCall) createSpace() (Object, error) {
	if !text(c.body["goal"]) {
		return nil, invalid
	}
	owner, daemon, scope := str(c.auth, "owner_id"), str(c.auth, "daemon_id"), obj(c.body, "scope")
	state := "awaiting_attach"
	createdByUser := str(c.auth, "role") == "user"
	if createdByUser {
		owner = str(c.auth, "subject")
		binding, err := c.userDaemonBinding(owner)
		if err != nil {
			return nil, err
		}
		daemon = str(binding, "daemon_id")
		grant := obj(binding, "scope")
		scope = Object{"directories": slices.Clone(list(grant, "directories")), "actions": slices.Clone(list(grant, "actions"))}
		state = "ready"
	} else {
		if !collabScope(c.body["scope"]) {
			return nil, invalid
		}
		if !narrower(scope, obj(c.auth, "scope")) {
			return nil, forbidden
		}
	}
	key := randomCollabID()
	value := Object{"space_id": key, "goal": c.body["goal"], "scope": scope, "owner_id": owner,
		"daemon_id": daemon, "state": state, "initiator": c.auth["subject"]}
	if err := collabSave(c.tx, spaces, key, value); err != nil {
		return nil, err
	}
	if createdByUser {
		c.space = value
		if _, err := c.notice("wake", Object{"scope": scope}); err != nil {
			return nil, err
		}
	}
	// An unsolicited Router reply is a log entry, with no Daemon delivery target.
	for _, text := range []string{
		"我是这个项目的 Router。我可以查看项目、成员和协作日志，给已加入的 Worker 分派任务。受控 Worker 由 Daemon 自动认领并启动任务，自主 Worker 需要自己认领。",
		"我可以申请启动受控 Worker，待你批准后在后台启动。后台 Worker 没有终端窗口，也不能接管。我可以指导正在运行的受控任务、请求取消任务，并在任务结清后结束项目。",
		"使用 app-server 运行时，你在这里发来的消息会在本轮成功结束后自动收到我的最终回复。",
	} {
		id := randomCollabID()
		if _, err := c.event("router-intro:"+id, "reply", key, 1, Object{
			"work_id": id, "space_id": key, "kind": "reply", "text": text, "created_at": c.now,
		}); err != nil {
			return nil, err
		}
	}
	return value, nil
}

func (c *collabCall) userCreatedSpace() bool {
	owner := str(c.space, "owner_id")
	return owner != "" && owner == str(c.space, "initiator")
}

func (c *collabCall) saveSpace(state string) error {
	if state == "unknown" {
		claim, err := c.latestRouterClaim(str(c.space, "space_id"))
		if err != nil {
			return err
		}
		if enum("claimed", "started")(claim["state"]) {
			claim["state"], claim["router_epoch"], claim["rewake_required"] = "unknown", routerEpoch(claim)+1, true
			if err := collabSave(c.tx, claims, str(claim, "claim_id"), claim); err != nil {
				return err
			}
		}
	}
	c.space["state"] = state
	return collabSave(c.tx, spaces, str(c.space, "space_id"), c.space)
}

func (c *collabCall) worker() (Object, error) {
	w, err := collabGet(c.tx, workers, str(c.auth, "subject"))
	if err == notFound {
		return nil, forbidden
	}
	if err != nil {
		return nil, err
	}
	if str(w, "space_id") != c.p["space"] {
		return nil, forbidden
	}
	return w, nil
}

func (c *collabCall) spaceOperation() (Object, error) {
	key := c.p["space"]
	switch c.route.path {
	case "spaces/:space/cooperative-registrations":
		return c.cooperativeRegistration()
	case cooperativeMembershipRoute, "spaces/:space/tasks/:task/cooperative-prepare":
		return c.cooperativePrepare()
	case workerInboxRoute, workerInboxItemRoute, workerInboxAckRoute,
		routerInboxRoute, routerInboxItemRoute, routerInboxAckRoute:
		return c.inbox()
	case workerMessageRoute:
		return c.sendWorkerMessage()
	case "spaces/:space/workers/:worker/claims":
		if c.auth["attach_mode"] != cooperative {
			return nil, forbidden
		}
		w, err := c.worker()
		if err != nil {
			return nil, err
		}
		return c.cooperativeClaim(w)
	case "spaces/:space":
		items, err := collabList(c.tx, tasks, key)
		if str(c.auth, "role") == "worker" {
			items = slices.DeleteFunc(items, func(t Object) bool {
				return str(t, "worker_id") != str(c.auth, "subject") ||
					(t["execution_mode"] == cooperative && (c.auth["attach_mode"] != cooperative || num(t, "membership_epoch") != num(c.auth, "membership_epoch")))
			})
		}
		if err != nil {
			return nil, err
		}
		for _, task := range items {
			results, err := collabRows(c.tx, `SELECT data FROM collab_event WHERE stream=? AND kind='result' ORDER BY seq`, "task:"+str(task, "task_id"))
			if err != nil {
				return nil, err
			}
			if len(results) > 0 {
				task["result"] = results[0]
			}
		}
		return Object{"space": c.space, "tasks": items}, nil
	case "spaces/:space/workers":
		items, err := collabList(c.tx, workers, key)
		for _, item := range items {
			delete(item, "registration_hash")
			delete(item, "registration_grant")
		}
		return Object{"workers": items}, err
	case "spaces/:space/log":
		items, err := collabRows(c.tx, `SELECT json_object('cursor',cursor,'kind',kind,'seq',seq,'data',json(data)) FROM collab_event WHERE space_id=? AND cursor>? ORDER BY cursor`, key, c.after)
		return Object{"items": items}, err
	case "spaces/:space/artifacts":
		items, err := c.spaceArtifacts("")
		return Object{"artifacts": items}, err
	case "spaces/:space/attachments":
		return c.attach()
	case "spaces/:space/workers/:worker/detach":
		return c.detach()
	case "spaces/:space/wake":
		return c.wake()
	case "spaces/:space/tasks":
		return c.dispatch()
	case "spaces/:space/tasks/:task/reports":
		return c.report()
	case "spaces/:space/messages/:item/replies":
		return c.routerReply()
	case "spaces/:space/tasks/:task/artifacts", "spaces/:space/tasks/:task/artifacts/:artifact":
		return c.artifact()
	}
	if str(c.space, "state") == "finished" {
		return nil, conflict
	}
	switch c.route.path {
	case "spaces/:space/finish":
		if !text(c.body["summary"]) {
			return nil, invalid
		}
		n, err := c.unsettled("")
		if err != nil {
			return nil, err
		}
		if n != 0 || str(c.space, "state") == "unknown" {
			return nil, conflict
		}
		c.space["summary"] = c.body["summary"]
		if err := c.saveSpace("finished"); err != nil {
			return nil, err
		}
		_, err = c.tx.Exec(`UPDATE collab_claim SET data=json_set(data,'$.state','completed')
			WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.kind')='wake'`, key)
		return c.space, err
	case "spaces/:space/questions":
		if !text(c.body["text"]) {
			return nil, invalid
		}
		w, err := c.worker()
		if err != nil {
			return nil, err
		}
		if w["state"] != "attached" && !(w["attach_mode"] == cooperative && w["state"] == "detaching") {
			return nil, notReady
		}
		data := Object{"text": c.body["text"], "worker_id": w["worker_id"],
			"question_epoch": controlledEpoch(w), "attach_mode": w["attach_mode"], "delivery_state": "queued"}
		return c.notice("question", data)
	case "spaces/:space/decisions":
		if !text(c.body["question"]) {
			return nil, invalid
		}
		if !enum("ready", "running", "waiting_user")(c.space["state"]) {
			return nil, conflict
		}
		if err := c.saveSpace("waiting_user"); err != nil {
			return nil, err
		}
		return c.notice("decision", Object{"question": c.body["question"]})
	case "spaces/:space/tasks/:task/steer", "spaces/:space/tasks/:task/cancel":
		if terminal(str(c.task, "state")) {
			return nil, conflict
		}
		kind, field := "steer", "instruction"
		if strings.HasSuffix(c.route.path, "/cancel") {
			kind, field = "cancel", "reason"
		}
		if !text(c.body[field]) {
			return nil, invalid
		}
		if c.task["execution_mode"] == cooperative {
			if kind == "steer" {
				return nil, capabilityUnavailable
			}
			return c.cancelCooperative(c.task, c.body[field])
		}
		if kind == "cancel" {
			c.task["cancel_requested"] = true

			if err := collabSave(c.tx, tasks, c.p["task"], c.task); err != nil {
				return nil, err
			}
		}
		work := Object{"task_id": c.p["task"], field: c.body[field]}
		bindWorkerInbox(work, str(c.task, "worker_id"), controlledEpoch(c.task))
		work["delivery_state"] = "queued"
		if kind == "cancel" {
			work["worker_id"], work["target_role"] = c.task["worker_id"], "worker"
		}
		return c.notice(kind, work)
	}
	return nil, notFound
}

func randomCollabID() string { return rand.Text() }

func (c *collabCall) unsettled(worker string) (int, error) {
	var n int
	err := c.tx.QueryRow(`SELECT count(*) FROM collab_task WHERE json_extract(data,'$.space_id')=? AND
	(?='' OR json_extract(data,'$.worker_id')=?) AND json_extract(data,'$.state') IN ('accepted','running','unknown')`, str(c.space, "space_id"), worker, worker).Scan(&n)
	return n, err
}

func collabCapabilities(b Object, names ...string) bool {
	for _, name := range names {
		if b[name] != true {
			return false
		}
	}
	return true
}

func (c *collabCall) attach() (Object, error) {
	b := c.body
	if enum("claude_code", "trae")(b["tool"]) {
		return nil, notReady
	}
	if (has(b, "attach_mode") && b["attach_mode"] != "controlled") || str(b, "tool") != "codex" || !collabPath(b["cwd"]) || !id(b["session_id"]) || !text(b["attach_proof"]) {
		return nil, invalid
	}
	if str(b, "session_id") != str(c.auth, "session_id") || filepath.Clean(str(b, "cwd")) != str(c.auth, "cwd") ||
		collabDigest([]byte(str(b, "attach_proof"))) != str(c.auth, "attach_proof_hash") {
		return nil, forbidden
	}
	if str(c.space, "state") == "finished" || str(c.space, "state") == "unknown" {
		return nil, conflict
	}
	if !collabCapabilities(obj(b, "capabilities"), "bind_existing", "input_busy", "exclusive_turn") {
		return nil, notReady
	}
	registered, err := collabGet(c.tx, daemons, str(c.auth, "daemon_id"))
	if err == notFound {
		return nil, notReady
	}
	if err != nil {
		return nil, err
	}
	if !collabCapabilities(registered, "bind_existing", "input_busy", "exclusive_turn") ||
		!slices.Contains(list(registered, "tools"), "codex") {
		return nil, notReady
	}
	name, err := c.safeCollabName(str(b, "session_name"))
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = str(c.auth, "session_name")
	}
	displayName := str(b, "display_name")
	if displayName != "" {
		name, err = c.safeCollabName(displayName)
		if err != nil {
			return nil, err
		}
	}
	if strings.Contains(name, str(b, "attach_proof")) || strings.Contains(displayName, str(b, "attach_proof")) {
		name, displayName = "", ""
	}
	caps := obj(b, "capabilities")
	caps["self_pull"], caps["self_report"] = false, true
	key := str(c.auth, "subject")
	existing, err := collabGet(c.tx, workers, key)
	if existing["attach_mode"] == cooperative {
		return nil, forbidden
	}
	if displayName == "" {
		displayName = str(existing, "display_name")
		if displayName != "" || name == "" {
			name = str(existing, "session_name")
		}
	}
	if err == nil && str(existing, "state") != "detached" {
		previousCaps := obj(existing, "capabilities")
		if previousCaps == nil {
			return nil, conflict
		}
		previousCaps["self_pull"], previousCaps["self_report"] = false, true
		if str(existing, "space_id") != c.p["space"] || !same(previousCaps, caps) {
			return nil, conflict
		}
		update := !has(existing, "membership_epoch")
		if update {
			existing["attach_mode"], existing["identity_source"], existing["membership_epoch"] = "controlled", "host_verified", int64(1)
		}
		if displayName != "" && displayName != str(existing, "display_name") {
			existing["display_name"] = displayName
			update = true
		}
		if name != str(existing, "session_name") {
			existing["session_name"] = name
			update = true
		}
		if update {
			return existing, collabSave(c.tx, workers, key, existing)
		}
		return existing, nil
	}
	if err != nil && err != notFound {
		return nil, err
	}
	var n int
	if err = c.tx.QueryRow(`SELECT count(*) FROM collab_worker WHERE json_extract(data,'$.daemon_id')=? AND
	json_extract(data,'$.tool')=? AND json_extract(data,'$.session_id')=? AND json_extract(data,'$.state')!='detached'`,
		c.auth["daemon_id"], b["tool"], b["session_id"]).Scan(&n); err != nil {
		return nil, err
	}
	if n != 0 {
		return nil, conflict
	}
	w := Object{"worker_id": key, "space_id": c.p["space"], "daemon_id": c.auth["daemon_id"], "tool": b["tool"],
		"session_id": b["session_id"], "cwd": c.auth["cwd"], "state": "attached", "capabilities": b["capabilities"]}
	if name != "" {
		w["session_name"] = name
	}
	epoch := num(c.auth, "membership_epoch")
	w["attach_mode"], w["identity_source"], w["membership_epoch"] = "controlled", "host_verified", epoch
	if displayName != "" {
		w["display_name"] = displayName
	}
	if err := collabSave(c.tx, workers, key, w); err != nil {
		return nil, err
	}
	if str(c.space, "state") == "awaiting_attach" {
		return w, c.saveSpace("ready")
	}
	return w, nil
}

func (c *collabCall) detach() (Object, error) {
	w, err := c.worker()
	if err != nil {
		return nil, err
	}
	coop := w["attach_mode"] == cooperative
	if coop != (c.auth["attach_mode"] == cooperative) {
		return nil, forbidden
	}
	if coop {
		if w["state"] == "detached" {
			return publicFields(w, "worker_id", "state", "membership_epoch"), nil
		}
		if err := c.cancelCooperativeQueue(w); err != nil {
			return nil, err
		}
	} else if str(c.space, "state") == "finished" {
		return nil, conflict
	}
	n, err := c.inFlight(str(w, "worker_id"))
	if err != nil {
		return nil, err
	}
	w["state"] = "detached"
	if n != 0 {
		w["state"] = "detaching"
	}
	if err := collabSave(c.tx, workers, str(w, "worker_id"), w); err != nil {
		return nil, err
	}
	if err := c.settleSpace(); err != nil {
		return nil, err
	}
	if coop {
		return publicFields(w, "worker_id", "state", "membership_epoch"), nil
	}
	return w, nil
}

func (c *collabCall) inFlight(worker string) (int, error) {
	var n int
	err := c.tx.QueryRow(`SELECT count(*) FROM collab_task WHERE json_extract(data,'$.space_id')=? AND
	(?='' OR json_extract(data,'$.worker_id')=?) AND json_extract(data,'$.claim_id')!=''
	AND json_extract(data,'$.state') IN ('accepted','running','unknown')`, c.space["space_id"], worker, worker).Scan(&n)
	return n, err
}

func (c *collabCall) settleSpace() error {
	if c.userCreatedSpace() {
		return nil
	}
	space := str(c.space, "space_id")
	n, err := c.inFlight("")
	if err != nil {
		return err
	}
	var attached int
	if err = c.tx.QueryRow(`SELECT count(*) FROM collab_worker WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state')='attached'`, space).Scan(&attached); err != nil {
		return err
	}
	if n == 0 && attached == 0 && enum("ready", "running", "waiting_user")(c.space["state"]) {
		return c.saveSpace("awaiting_attach")
	}
	return nil
}

func (c *collabCall) notice(kind string, data Object) (Object, error) {
	key := randomCollabID()
	data["work_id"], data["space_id"], data["daemon_id"], data["kind"], data["created_at"] = key, c.space["space_id"], c.space["daemon_id"], kind, c.now
	if has(data, "delivery_state") && !has(data, "cooperative_worker_id") {
		data["delivery_id"] = key
	}
	if (has(data, "cooperative_worker_id") || has(data, "question_epoch")) && len(jsonBytes(data)) > maxCooperativeInboxItem {
		return nil, tooLarge
	}
	_, err := c.event("notice:"+key, kind, str(c.space, "space_id"), 1, data)
	return data, err
}

func (c *collabCall) wake() (Object, error) {
	w, err := c.worker()
	if err == forbidden && c.initiator() {
		return nil, notReady
	}
	if err != nil {
		return nil, err
	}
	if !c.initiator() {
		return nil, forbidden
	}
	if str(w, "state") != "attached" || !enum("ready", "running")(c.space["state"]) {
		return nil, notReady
	}
	prior, err := c.latestRouterClaim(str(c.space, "space_id"))
	if err != nil {
		return nil, err
	}
	return c.notice("wake", c.routerWakeWork(prior))
}

func (c *collabCall) routerWakeWork(prior Object) Object {
	work := Object{"scope": c.space["scope"]}
	if prior != nil {
		work["previous_claim_id"] = prior["claim_id"]
		if session := str(prior, "session_id"); session != "" {
			work["session_id"] = session
		}
		if str(prior, "state") != "completed" {
			work["notification_only"] = true
		}
	}
	return work
}

func (c *collabCall) queueIdleRouterWake() error {
	space := str(c.space, "space_id")
	prior, err := c.latestRouterClaim(space)
	if err != nil || prior != nil && prior["state"] != "completed" {
		return err
	}
	var pending bool
	if err := c.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_event
		WHERE space_id=? AND kind='wake' AND COALESCE(json_extract(data,'$.notification_only'),0)=0
		AND COALESCE(json_extract(data,'$.previous_claim_id'),'')=?
		AND NOT EXISTS(SELECT 1 FROM collab_claim WHERE json_extract(collab_claim.data,'$.work_id')=json_extract(collab_event.data,'$.work_id')))`,
		space, str(prior, "claim_id")).Scan(&pending); err != nil || pending {
		return err
	}
	_, err = c.notice("wake", c.routerWakeWork(prior))
	return err
}

func (c *collabCall) latestRouterClaim(spaceID string) (Object, error) {
	items, err := collabRows(c.tx, `SELECT cl.data FROM collab_event e
		JOIN collab_claim cl ON cl.id=json_extract(e.data,'$.work_id')
		WHERE e.space_id=? AND e.kind='wake' ORDER BY e.cursor DESC LIMIT 1`, spaceID)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return items[0], nil
}

func dispatchableSpace(state any) bool {
	return enum("ready", "running", "waiting_user")(state)
}

func (c *collabCall) dispatch() (Object, error) {
	b := c.body
	if !id(b["worker_id"]) || !text(b["instruction"]) || !collabScope(b["scope"]) {
		return nil, invalid
	}
	if !narrower(obj(b, "scope"), obj(c.space, "scope")) {
		return nil, forbidden
	}
	w, err := collabGet(c.tx, workers, str(b, "worker_id"))
	if err != nil {
		return nil, err
	}
	if str(w, "space_id") != c.p["space"] {
		return nil, forbidden
	}
	if str(w, "state") != "attached" || !dispatchableSpace(c.space["state"]) {
		return nil, notReady
	}
	key := randomCollabID()
	t := Object{"task_id": key, "space_id": c.space["space_id"], "worker_id": b["worker_id"], "instruction": b["instruction"], "scope": b["scope"],
		"state": "accepted", "claim_id": "", "queued": true, "cancel_requested": false, "created_at": c.now}
	title, err := c.safeCollabName(str(b, "title"))
	if err != nil {
		return nil, err
	}
	if title != "" {
		t["title"] = title
	}
	t["membership_epoch"] = controlledEpoch(w)
	work := Object{"task": t}
	bindWorkerInbox(work, str(w, "worker_id"), controlledEpoch(w))
	out := Object{"task_id": key, "state": "accepted"}
	if w["attach_mode"] == cooperative {
		if w["execution_eligible"] != true || !within(str(w, "cwd"), obj(b, "scope")) {
			return nil, forbidden
		}
		t["execution_mode"] = cooperative
		work["cooperative_worker_id"], work["membership_epoch"] = w["worker_id"], w["membership_epoch"]
		out["delivery_state"] = "waiting_for_claim"
	}
	if err := collabSave(c.tx, tasks, key, t); err != nil {
		return nil, err
	}
	_, err = c.notice("task", work)
	return out, err
}

func (c *collabCall) report() (Object, error) {
	b, t := c.body, c.task
	kind := str(b, "kind")
	coop := t["execution_mode"] == cooperative
	assignSeq := !has(b, "seq") && kind == "result" && !coop && c.auth["attach_mode"] == "controlled"
	if (!assignSeq && !integer(1, 1<<62)(b["seq"])) || !enum("progress", "result", "blocked")(b["kind"]) ||
		((assignSeq || has(b, "evidence")) && obj(b, "evidence") == nil) || (has(b, "summary") && !text(b["summary"])) {
		return nil, invalid
	}
	if str(c.auth, "task_id") != c.p["task"] || str(c.auth, "claim_id") != str(t, "claim_id") {
		return nil, forbidden
	}
	if coop != (c.auth["attach_mode"] == cooperative) {
		return nil, forbidden
	}
	if coop && (!shape(b, map[string]rule{"request_id": id, "seq": integer(1, 1<<62), "kind": enum("progress", "blocked", "result")}, map[string]rule{"summary": text, "artifact_ids": array(id), "evidence": func(v any) bool { return str(b, "kind") == "result" && c.validateSelfReport(obj(b, "evidence")) }}) || str(b, "kind") == "result" && !has(b, "evidence")) {
		return nil, invalid
	}
	if has(b, "artifact_ids") {
		if !array(id)(b["artifact_ids"]) {
			return nil, invalid
		}
		for _, artifact := range list(b, "artifact_ids") {
			var published bool
			err := c.tx.QueryRow("SELECT EXISTS(SELECT 1 FROM collab_artifact WHERE task_id=? AND id=? AND bytes IS NOT NULL)", c.p["task"], artifact).Scan(&published)
			if err != nil {
				return nil, err
			}
			if !published {
				return nil, notReady
			}
		}
	}
	data := Object{}
	for _, key := range []string{"kind", "evidence", "summary", "artifact_ids"} {
		if has(b, key) {
			data[key] = b[key]
		}
	}
	var seq int64
	if !assignSeq {
		seq = num(b, "seq")
	}
	var previous int64
	if err := c.tx.QueryRow("SELECT COALESCE(MAX(seq),0) FROM collab_event WHERE stream=?", "task:"+c.p["task"]).Scan(&previous); err != nil {
		return nil, err
	}
	if !assignSeq && seq <= previous {
		return c.event("task:"+c.p["task"], kind, c.p["space"], seq, data)
	}
	if kind != "result" && !enum("running", "unknown")(t["state"]) {
		return nil, conflict
	}
	evidence := obj(b, "evidence")
	if kind == "result" {
		if !enum("succeeded", "failed", "cancelled")(evidence["state"]) || (!coop && !matchingTurn(t, evidence)) {
			return nil, conflict
		}
		var prior string
		err := c.tx.QueryRow("SELECT data FROM collab_event WHERE stream=? AND kind='result'", "task:"+c.p["task"]).Scan(&prior)
		if err == nil {
			if prior == string(jsonBytes(data)) {
				return Object{"last_seq": previous}, nil
			}
			return nil, resultConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if coop {
			if terminal(str(t, "state")) {
				return nil, conflict
			}
			if err := c.finishCooperative(evidence); err != nil {
				return nil, err
			}
		}
		t["result_received"], t["result_at"] = true, c.now
		if terminal(str(t, "state")) && t["state"] != evidence["state"] {
			t["result_conflict"] = true
		}
		if err := collabSave(c.tx, tasks, c.p["task"], t); err != nil {
			return nil, err
		}
	}
	out, err := c.event("task:"+c.p["task"], kind, c.p["space"], seq, data)
	if err != nil {
		return nil, err
	}
	if coop && kind == "progress" && t["state"] == "unknown" {
		t["state"] = "running"
		if err := collabSave(c.tx, tasks, c.p["task"], t); err != nil {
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
	if kind == "result" && str(c.space, "state") != "finished" {
		if _, err := c.notice("result_available", Object{"task_id": c.p["task"], "delivery_state": "queued"}); err != nil {
			return nil, err
		}
	}
	if !coop && kind == "blocked" && str(c.space, "state") != "unknown" {
		if err := c.saveSpace("waiting_user"); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func matchingTurn(t, e Object) bool {
	return str(t, "turn_id") != "" && str(t, "turn_id") == str(e, "turn_id") &&
		str(t, "session_id") == str(e, "session_id") && str(t, "claim_id") == str(e, "claim_id") &&
		str(t, "task_id") == str(e, "task_id")
}

func (c *collabCall) releaseTask(t Object) error {
	w, err := collabGet(c.tx, workers, str(t, "worker_id"))
	if err != nil {
		return err
	}
	n, err := c.inFlight(str(w, "worker_id"))
	if err != nil {
		return err
	}
	if n == 0 && str(w, "state") == "detaching" {
		w["state"] = "detached"
		if err := collabSave(c.tx, workers, str(w, "worker_id"), w); err != nil {
			return err
		}
	}
	if str(c.space, "state") == "unknown" {
		return c.settleTaskUnknown()
	}
	return c.settleSpace()
}

func (c *collabCall) artifact() (Object, error) {
	task := c.p["task"]
	if str(c.auth, "task_id") != task || str(c.auth, "claim_id") != str(c.task, "claim_id") {
		return nil, forbidden
	}
	if c.route.method == "PUT" {
		var raw []byte
		err := c.tx.QueryRow("SELECT metadata FROM collab_artifact WHERE task_id=? AND id=?", task, c.p["artifact"]).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, notReady
		}
		if err != nil {
			return nil, err
		}
		meta, err := collabObject(raw)
		if err != nil {
			return nil, err
		}
		if num(meta, "size") != int64(len(c.bytes)) || str(meta, "hash") != collabDigest(c.bytes) {
			return nil, conflict
		}
		_, err = c.tx.Exec("UPDATE collab_artifact SET bytes=? WHERE task_id=? AND id=? AND bytes IS NULL", c.bytes, task, c.p["artifact"])
		return nil, err
	}
	b := c.body
	if !id(b["artifact_id"]) || !hash(b["hash"]) || !integer(0, maxArtifact)(b["size"]) || !mediaType(b["type"]) {
		return nil, invalid
	}
	meta := Object{"artifact_id": b["artifact_id"], "hash": b["hash"], "size": b["size"], "type": b["type"], "task_id": task}
	var raw string
	err := c.tx.QueryRow("SELECT metadata FROM collab_artifact WHERE task_id=? AND id=?", task, b["artifact_id"]).Scan(&raw)
	if err == nil {
		if raw != string(jsonBytes(meta)) {
			return nil, conflict
		}
		return meta, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var total, count int64
	if err := c.tx.QueryRow("SELECT COALESCE(SUM(json_extract(metadata,'$.size')),0),COUNT(*) FROM collab_artifact WHERE task_id=?", task).Scan(&total, &count); err != nil {
		return nil, err
	}
	if total+num(b, "size") > maxTaskBytes || count >= 256 {
		return nil, tooLarge
	}
	_, err = c.tx.Exec("INSERT INTO collab_artifact(task_id,id,metadata) VALUES(?,?,?)", task, b["artifact_id"], jsonBytes(meta))
	return meta, err
}

func (c *collabCall) control() (Object, error) {
	daemon := str(c.auth, "daemon_id")
	switch c.route.path {
	case "daemons/:daemon/capabilities":
		caps := obj(c.body, "capabilities")
		if !shape(caps, map[string]rule{"tools": array(enum("codex", "claude_code"))}, map[string]rule{
			"ws_wakeup": boolean, "http_fallback": boolean, "bind_existing": boolean, "input_busy": boolean, "steer_supported": boolean,
			"exclusive_turn": boolean, "resume": boolean, "orphan_reconcile": boolean, "visible_spawn": boolean, "background_spawn": boolean,
			"host_mode": enum("real", "mock"),
		}) {
			return nil, invalid
		}
		tools := list(caps, "tools")
		caps["tools"] = []string{}
		if slices.Contains(tools, "codex") {
			caps["tools"] = []string{"codex"}
		}
		caps["ws_wakeup"], caps["http_fallback"] = false, true
		if err := collabSave(c.tx, daemons, daemon, caps); err != nil {
			return nil, err
		}
		caps["cooperative_attach_v1"] = true
		return caps, nil
	case "daemons/:daemon/receipts":
		return c.deliveryReceipt()
	case "daemons/:daemon/work":
		return c.work()
	case "claims":
		return c.claim()
	case "claims/:claim/events":
		return c.claimEvent()
	}
	return nil, notFound
}

// Claim replay preserves the original binding, but cannot grant a first start
// after the task has been cancelled.
func (c *collabCall) checkTaskClaimStart(cl Object) error {
	if _, err := collabGet(c.tx, spaces, str(cl, "space_id")); err != nil {
		return err
	}
	if str(cl, "kind") != "task" || str(cl, "state") != "claimed" {
		return nil
	}
	task, err := collabGet(c.tx, tasks, str(cl, "task_id"))
	if err != nil {
		return err
	}
	if task["cancel_requested"] == true && str(task, "turn_id") == "" {
		return taskCancelPending
	}
	return nil
}

func (c *collabCall) claim() (Object, error) {
	b := c.body
	daemon := str(c.auth, "daemon_id")
	if str(b, "daemon_id") != daemon {
		return nil, forbidden
	}
	if !id(b["work_id"]) {
		return nil, invalid
	}
	key := str(b, "work_id")
	item, err := c.workItem(key)
	if err != nil {
		return nil, err
	}
	if str(item, "daemon_id") != daemon {
		return nil, forbidden
	}
	space := str(item, "space_id")
	c.space, err = collabGet(c.tx, spaces, space)
	if err != nil {
		return nil, err
	}
	if str(c.space, "owner_id") != str(c.auth, "owner_id") || !narrower(obj(c.space, "scope"), obj(c.auth, "scope")) {
		return nil, forbidden
	}
	prior, err := collabGet(c.tx, claims, key)
	if err == nil {
		if !c.controlsClaim(prior) {
			return nil, conflict
		}
		if err := c.checkTaskClaimStart(prior); err != nil {
			return nil, err
		}
		return publicClaim(prior), nil
	}
	if err != notFound {
		return nil, err
	}
	caps, err := collabGet(c.tx, daemons, daemon)
	if err == notFound {
		return nil, notReady
	}
	if err != nil {
		return nil, err
	}
	if !slices.Contains(list(caps, "tools"), "codex") {
		return nil, notReady
	}
	kind := str(item, "kind")
	cl := Object{"claim_id": key, "work_id": key, "kind": kind, "space_id": space, "daemon_id": daemon, "scope": c.space["scope"], "state": "claimed", "controller": c.auth["subject"], "controller_grant": collabDigest([]byte(c.secret)), "owner_id": c.auth["owner_id"], "work": item}
	hostMode := str(caps, "host_mode")
	if hostMode == "" {
		hostMode = "unknown"
	}
	cl["host_mode"] = hostMode
	switch kind {
	case "wake":
		if str(c.space, "state") != "ready" || !collabCapabilities(caps, "resume", "orphan_reconcile") {
			return nil, notReady
		}
		prior, err := c.latestRouterClaim(str(c.space, "space_id"))
		if err != nil {
			return nil, err
		}
		if item["notification_only"] == true || str(item, "previous_claim_id") != str(prior, "claim_id") ||
			prior != nil && str(prior, "state") != "completed" {
			return nil, notReady
		}
		if prior != nil {
			cl["router_epoch"] = routerEpoch(prior) + 1
		}
		if session := str(item, "session_id"); session != "" {
			cl["session_id"] = session
		}
		var active int
		if err := c.tx.QueryRow(`SELECT count(*) FROM collab_space WHERE json_extract(data,'$.daemon_id')=? AND json_extract(data,'$.state') IN ('running','waiting_user','unknown')`, daemon).Scan(&active); err != nil {
			return nil, err
		}
		if active >= 3 {
			return nil, notReady
		}
		if err := c.saveSpace("running"); err != nil {
			return nil, err
		}
	case "task":
		t, err := collabGet(c.tx, tasks, str(obj(item, "task"), "task_id"))
		if err != nil {
			return nil, err
		}
		w, err := collabGet(c.tx, workers, str(t, "worker_id"))
		if err != nil {
			return nil, err
		}
		if t["execution_mode"] == cooperative || w["attach_mode"] == cooperative {
			return nil, capabilityUnavailable
		}
		if t["cancel_requested"] == true && b["revoked_before_start"] == true {
			if str(t, "state") != "accepted" || str(t, "claim_id") != "" {
				return nil, conflict
			}
			t["state"], t["queued"], t["revoked_before_start"] = "cancelled", false, true
			t["finished_at"] = c.now
			cl["task_id"], cl["state"] = t["task_id"], "completed"
			if err := collabSave(c.tx, tasks, str(t, "task_id"), t); err != nil {
				return nil, err
			}
			break
		}
		if str(t, "state") != "accepted" || t["cancel_requested"] == true || b["revoked_before_start"] == true || str(w, "state") != "attached" ||
			has(t, "membership_epoch") && controlledEpoch(t) != controlledEpoch(w) ||
			!enum("ready", "running")(c.space["state"]) || !collabCapabilities(caps, "bind_existing", "input_busy", "exclusive_turn", "orphan_reconcile") {
			return nil, notReady
		}
		if b["input_busy"] != false || b["exclusive_turn"] != true || str(b, "session_id") != str(w, "session_id") {
			return nil, notReady
		}
		var active bool
		if err := c.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_task WHERE json_extract(data,'$.worker_id')=? AND json_extract(data,'$.claim_id')!='' AND json_extract(data,'$.state') IN ('accepted','running','unknown'))`, w["worker_id"]).Scan(&active); err != nil {
			return nil, err
		}
		if active {
			return nil, conflict
		}
		t["claim_id"], t["queued"], t["session_id"] = key, false, w["session_id"]
		t["host_mode"], t["membership_epoch"] = hostMode, controlledEpoch(w)
		cl["task_id"], cl["scope"], cl["session_id"] = t["task_id"], t["scope"], w["session_id"]
		if err := c.saveSpace("running"); err != nil {
			return nil, err
		}
		if err := collabSave(c.tx, tasks, str(t, "task_id"), t); err != nil {
			return nil, err
		}
	case "spawn":
		sp, err := collabGet(c.tx, spawns, str(item, "spawn_id"))
		if err != nil {
			return nil, err
		}
		if str(sp, "state") != "approved" || num(sp, "expires_at") <= c.now || !collabCapabilities(caps, "background_spawn", "orphan_reconcile") || str(c.space, "state") == "finished" {
			return nil, notReady
		}
		cl["spawn_id"] = sp["spawn_id"]
	default:
		return nil, notReady
	}
	if err := collabSave(c.tx, claims, key, cl); err != nil {
		return nil, err
	}
	return publicClaim(cl), nil
}

func (c *collabCall) workItem(key string) (Object, error) {
	var raw []byte
	err := c.tx.QueryRow(`SELECT data FROM collab_event WHERE stream=?`, "notice:"+key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound
	}
	if err != nil {
		return nil, err
	}
	return collabObject(raw)
}

func (c *collabCall) claimEvent() (Object, error) {
	key := c.p["claim"]
	cl, err := collabGet(c.tx, claims, key)
	if err != nil {
		return nil, err
	}
	if !c.controlsClaim(cl) {
		return nil, forbidden
	}
	space := str(cl, "space_id")
	c.space, err = collabGet(c.tx, spaces, space)
	if err != nil {
		return nil, err
	}
	if str(c.space, "owner_id") != str(c.auth, "owner_id") || !narrower(obj(c.space, "scope"), obj(c.auth, "scope")) {
		return nil, forbidden
	}
	b := c.body
	kind := str(b, "kind")
	if !integer(1, 1<<62)(b["seq"]) || !enum("started", "bound", "stopped", "unknown", "failed", "resumed", "cancel_ack", "reconcile")(kind) {
		return nil, invalid
	}
	data := Object{"kind": kind}
	if has(b, "evidence") {
		data["evidence"] = b["evidence"]
	}
	seq := num(b, "seq")
	stream := "claim:" + key
	var previous int64
	if err := c.tx.QueryRow("SELECT COALESCE(MAX(seq),0) FROM collab_event WHERE stream=?", stream).Scan(&previous); err != nil {
		return nil, err
	}
	if seq <= previous {
		return c.event(stream, kind, space, seq, data)
	}
	if kind == "stopped" && str(cl, "kind") == "task" && str(cl, "state") == "completed" {
		var prior string
		err := c.tx.QueryRow("SELECT data FROM collab_event WHERE stream=? AND kind='stopped' ORDER BY seq LIMIT 1", stream).Scan(&prior)
		if err == nil {
			if prior == string(jsonBytes(data)) {
				return Object{"last_seq": previous}, nil
			}
			return nil, eventConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	reconcileStoppedRouter := kind == "reconcile" && str(cl, "kind") == "wake" &&
		str(cl, "state") == "completed" && str(c.space, "state") == "unknown"
	if str(c.space, "state") == "finished" && !(str(cl, "kind") == "task" && kind == "stopped") || str(cl, "state") == "failed" ||
		str(cl, "state") == "completed" && !reconcileStoppedRouter && !(str(cl, "kind") == "task" && kind == "stopped") {
		return nil, conflict
	}
	switch str(cl, "kind") {
	case "task":
		err = c.taskClaimEvent(cl, kind, obj(b, "evidence"))
	case "spawn":
		err = c.spawnClaimEvent(cl, kind, obj(b, "evidence"))
	case "wake":
		err = c.routerClaimEvent(cl, kind, obj(b, "evidence"))
	}
	if err != nil {
		return nil, err
	}
	if err := collabSave(c.tx, claims, key, cl); err != nil {
		return nil, err
	}
	return c.event(stream, kind, space, seq, data)
}

func (c *collabCall) taskClaimEvent(cl Object, kind string, e Object) error {
	key := str(cl, "task_id")
	t, err := collabGet(c.tx, tasks, key)
	if err != nil {
		return err
	}
	if terminal(str(t, "state")) {
		// Older records may have been completed by the summary alone.
		if kind == "stopped" && t["execution_stopped"] != true && matchingTurn(t, e) &&
			enum("succeeded", "failed", "cancelled")(e["state"]) {
			if t["state"] != e["state"] {
				t["result_conflict"] = true
			}
			t["state"], t["execution_stopped"] = e["state"], true
			t["finished_at"] = c.now
			return collabSave(c.tx, tasks, key, t)
		}
		return conflict
	}
	if str(e, "task_id") != key || str(e, "claim_id") != str(cl, "claim_id") || str(e, "session_id") != str(t, "session_id") {
		return forbidden
	}
	switch kind {
	case "failed":
		if e["not_started"] != true || has(e, "turn_id") || str(t, "turn_id") != "" ||
			!enum("claimed", "unknown")(cl["state"]) || !enum("accepted", "unknown")(t["state"]) {
			return conflict
		}
		state := "failed"
		if t["cancel_requested"] == true {
			state = "cancelled"
			t["revoked_before_start"] = true
		}
		t["state"], cl["state"] = state, "completed"
	case "started":
		if str(t, "state") == "unknown" && str(cl, "state") == "unknown" && str(t, "turn_id") == "" && id(e["turn_id"]) {
			// An initial start acknowledgement can arrive after a restart.
			// Record its identity, then require reconciliation of current state.
			t["turn_id"], t["started_at"] = e["turn_id"], c.now
			break
		}
		if str(t, "state") != "accepted" || !id(e["turn_id"]) || str(cl, "state") != "claimed" {
			return conflict
		}
		t["turn_id"], t["state"], cl["state"] = e["turn_id"], "running", "started"
		t["started_at"] = c.now
	case "unknown":
		t["state"], cl["state"] = "unknown", "unknown"
		if err := c.saveSpace("unknown"); err != nil {
			return err
		}
	case "stopped", "reconcile":
		if kind == "reconcile" && e["state"] == "running" && str(e, "server_epoch") != c.s.serverEpoch {
			// Preserve sequence continuity when an old reconciliation is replayed
			// after another boot. The controller must obtain a current observation.
			if e["verified"] != true || !id(e["turn_id"]) ||
				str(t, "turn_id") != "" && !matchingTurn(t, e) {
				return conflict
			}
			return nil
		}
		if (kind == "reconcile" || kind == "stopped") && str(t, "state") == "unknown" && e["verified"] == true && str(t, "turn_id") == "" && id(e["turn_id"]) {
			t["turn_id"] = e["turn_id"]
		}
		if !matchingTurn(t, e) && !(str(t, "turn_id") == "" && e["revoked_before_start"] == true && t["cancel_requested"] == true && e["state"] == "cancelled") {
			return conflict
		}
		if kind == "reconcile" && str(t, "state") == "unknown" && e["state"] == "running" && e["verified"] == true {
			t["state"], cl["state"] = "running", "started"
			break
		}
		if !enum("succeeded", "failed", "cancelled")(e["state"]) {
			return conflict
		}
		var raw string
		err := c.tx.QueryRow("SELECT data FROM collab_event WHERE stream=? AND kind='result'", "task:"+key).Scan(&raw)
		if err == nil {
			report, err := collabObject([]byte(raw))
			if err != nil {
				return err
			}
			t["result_received"] = true
			if obj(report, "evidence")["state"] != e["state"] {
				t["result_conflict"] = true
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		t["state"], cl["state"], t["execution_stopped"] = e["state"], "completed", true
	case "cancel_ack":
		if t["cancel_requested"] != true {
			return conflict
		}
	default:
		return conflict
	}
	if terminal(str(t, "state")) {
		t["finished_at"] = c.now
	}
	if err := collabSave(c.tx, tasks, key, t); err != nil {
		return err
	}
	if terminal(str(t, "state")) {
		return c.releaseTask(t)
	}
	if kind == "reconcile" && str(c.space, "state") == "unknown" {
		return c.settleTaskUnknown()
	}
	return nil
}

func (c *collabCall) settleTaskUnknown() error {
	router, err := c.latestRouterClaim(str(c.space, "space_id"))
	if err != nil {
		return err
	}
	if router["rewake_required"] == true {
		return c.settleRouter()
	}
	return nil
}

func (c *collabCall) routerClaimEvent(cl Object, kind string, e Object) error {
	switch kind {
	case "started", "bound":
		if kind == "started" && str(cl, "state") == "unknown" && id(e["session_id"]) &&
			(str(cl, "session_id") == "" || str(cl, "session_id") == str(e, "session_id")) {
			cl["session_id"] = e["session_id"]
			return nil
		}
		if !id(e["session_id"]) || !enum("claimed", "started")(cl["state"]) || str(cl, "session_id") != "" && str(cl, "session_id") != str(e, "session_id") {
			return conflict
		}
		cl["session_id"], cl["state"] = e["session_id"], "started"
	case "stopped":
		if e["verified"] != true || str(e, "claim_id") != str(cl, "claim_id") ||
			!id(cl["session_id"]) || str(e, "session_id") != str(cl, "session_id") ||
			!enum("started", "unknown")(cl["state"]) {
			return conflict
		}
		cl["state"] = "completed"
		if err := collabSave(c.tx, claims, str(cl, "claim_id"), cl); err != nil {
			return err
		}
		return c.settleRouter()
	case "unknown", "failed":
		if str(cl, "state") != "unknown" {
			cl["state"], cl["router_epoch"] = "unknown", routerEpoch(cl)+1
		}
		// Persist this transition before saveSpace checks for a still-active Router.
		if err := collabSave(c.tx, claims, str(cl, "claim_id"), cl); err != nil {
			return err
		}
		return c.saveSpace("unknown")
	case "resumed", "reconcile":
		if kind == "resumed" && cl["rewake_required"] == true {
			return conflict
		}
		savedSession := str(cl, "session_id")
		if !id(e["session_id"]) || e["verified"] != true ||
			savedSession != "" && savedSession != str(e, "session_id") ||
			savedSession == "" && (kind != "reconcile" || str(e, "claim_id") != str(cl, "claim_id")) {
			return conflict
		}
		if kind == "reconcile" && e["state"] == "running" {
			if cl["state"] != "unknown" || cl["rewake_required"] == true ||
				str(e, "claim_id") != str(cl, "claim_id") {
				return conflict
			}
			if str(e, "server_epoch") != c.s.serverEpoch {
				return nil
			}
			latest, err := c.latestRouterClaim(str(c.space, "space_id"))
			if err != nil {
				return err
			}
			if str(latest, "claim_id") != str(cl, "claim_id") {
				return conflict
			}
			var unknown bool
			if err := c.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_task WHERE
				json_extract(data,'$.space_id')=? AND json_extract(data,'$.state')='unknown')`, c.space["space_id"]).Scan(&unknown); err != nil {
				return err
			}
			if unknown {
				return notReady
			}
			cl["state"], cl["session_id"] = "started", e["session_id"]
			active, err := c.inFlight("")
			if err != nil {
				return err
			}
			if active > 0 {
				return c.saveSpace("running")
			}
			return c.settleRouter()
		}
		retire := kind == "reconcile" && cl["rewake_required"] == true && str(cl, "state") == "unknown"
		if !retire && !enum("waiting_user", "unknown")(c.space["state"]) {
			return conflict
		}
		if retire || kind == "reconcile" && str(c.space, "state") == "unknown" {
			latest, err := c.latestRouterClaim(str(c.space, "space_id"))
			if err != nil {
				return err
			}
			if str(latest, "claim_id") != str(cl, "claim_id") {
				return conflict
			}
			var unknown bool
			if err := c.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_task
				WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state')='unknown')`, c.space["space_id"]).Scan(&unknown); err != nil {
				return err
			}
			if unknown {
				return notReady
			}
			cl["state"], cl["session_id"] = "completed", e["session_id"]
			return c.settleRouter()
		}
		var unknown, active int
		err := c.tx.QueryRow(`SELECT count(*) FILTER (WHERE json_extract(data,'$.state')='unknown'),
			count(*) FILTER (WHERE json_extract(data,'$.state')='running' OR (json_extract(data,'$.state')='accepted' AND json_extract(data,'$.claim_id')!='')) FROM collab_task WHERE json_extract(data,'$.space_id')=?`, c.space["space_id"]).Scan(&unknown, &active)
		if err != nil {
			return err
		}
		if unknown != 0 {
			return notReady
		}
		cl["state"], cl["session_id"] = "started", e["session_id"]
		state := "ready"
		if active > 0 {
			state = "running"
		}
		return c.saveSpace(state)
	default:
		return conflict
	}
	return nil
}

func (c *collabCall) settleRouter() error {
	var unknown, attached bool
	err := c.tx.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM collab_task WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state')='unknown'),
		EXISTS(SELECT 1 FROM collab_worker WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state')='attached')`,
		c.space["space_id"], c.space["space_id"]).Scan(&unknown, &attached)
	if err != nil {
		return err
	}
	if unknown {
		return c.saveSpace("unknown")
	}
	if attached {
		return c.saveSpace("ready")
	}
	if active, err := c.inFlight(""); err != nil {
		return err
	} else if active > 0 {
		return c.saveSpace("running")
	}
	if c.userCreatedSpace() {
		return c.saveSpace("ready")
	}
	return c.saveSpace("awaiting_attach")
}

func (c *collabCall) spawn() (Object, error) {
	path := c.route.path
	if path == "spaces/:space/spawns" {
		return c.requestSpawn()
	}
	if path == "approvals" {
		return c.approvals()
	}
	key := c.p["spawn"]
	sp, err := collabGet(c.tx, spawns, key)
	if err != nil {
		return nil, err
	}
	s, err := collabGet(c.tx, spaces, str(sp, "space_id"))
	if err != nil {
		return nil, err
	}
	switch path {
	case "spaces/:space/spawns/:spawn":
		if str(s, "space_id") != c.p["space"] || str(c.auth, "role") == "worker" && !c.initiator() {
			return nil, forbidden
		}
		if err := c.expireSpawn(sp); err != nil {
			return nil, err
		}
		return c.publicSpawn(sp), nil
	case "approvals/:spawn":
		if str(s, "owner_id") != str(c.auth, "subject") {
			return nil, forbidden
		}
		return c.decideSpawn(s, sp)
	case "spawns/:spawn/consume":
		if str(s, "owner_id") != str(c.auth, "owner_id") || str(sp, "daemon_id") != str(c.auth, "daemon_id") {
			return nil, forbidden
		}
		return c.consumeSpawn(sp)
	}
	return nil, notFound
}

func (c *collabCall) publicSpawn(sp Object) Object {
	out := Object{}
	for _, k := range []string{"spawn_id", "space_id", "daemon_id", "role", "cwd", "tool", "reason", "state", "expires_at", "binding_hash", "launch_state", "worker_id"} {
		if has(sp, k) {
			out[k] = sp[k]
		}
	}
	if str(sp, "state") == "approved" {
		switch {
		case str(sp, "launch_id") != "":
			out["ticket_state"] = "consumed"
		case num(sp, "expires_at") <= c.now:
			out["ticket_state"] = "expired"
		default:
			out["ticket_state"] = "available"
		}
	}
	return out
}

// CollabSpawnBinding implements the approval binding used by Server and Daemon.
func CollabSpawnBinding(spawn, space, daemon, role, cwd, tool, reason string, expires int64) string {
	return collabDigest(jsonBytes([]any{spawn, space, daemon, role, cwd, tool, reason, expires}))
}

func (c *collabCall) requestSpawn() (Object, error) {
	b := c.body
	if enum("claude_code", "trae")(b["tool"]) {
		return nil, notReady
	}
	if str(b, "tool") != "codex" || !id(b["role"]) || !text(b["reason"]) || !collabPath(b["cwd"]) {
		return nil, invalid
	}
	if !within(str(b, "cwd"), obj(c.space, "scope")) {
		return nil, forbidden
	}
	if str(c.space, "state") == "finished" {
		return nil, conflict
	}
	key := randomCollabID()
	cwd := filepath.Clean(str(b, "cwd"))
	deadline := c.now + collabTTL.Milliseconds()
	sp := Object{"spawn_id": key, "space_id": c.space["space_id"], "daemon_id": c.space["daemon_id"], "role": b["role"],
		"cwd": cwd, "tool": b["tool"], "reason": b["reason"], "state": "pending", "expires_at": deadline, "launch_state": "not_started"}
	sp["binding_hash"] = CollabSpawnBinding(key, str(sp, "space_id"), str(sp, "daemon_id"), str(b, "role"), cwd, str(b, "tool"), str(b, "reason"), deadline)
	if err := collabSave(c.tx, spawns, key, sp); err != nil {
		return nil, err
	}
	if _, err := c.event("spawn-request:"+key, "spawn_requested", str(c.space, "space_id"), 1, Object{
		"spawn_id": key, "space_id": c.space["space_id"], "created_at": c.now, "reason": b["reason"],
	}); err != nil {
		return nil, err
	}
	return Object{"spawn_id": key, "state": "pending", "expires_at": deadline}, nil
}

func (c *collabCall) expireSpawn(sp Object) error {
	if str(sp, "state") != "pending" || num(sp, "expires_at") > c.now {
		return nil
	}
	sp["state"] = "expired"
	return collabSave(c.tx, spawns, str(sp, "spawn_id"), sp)
}

func (c *collabCall) approvals() (Object, error) {
	items, err := collabRows(c.tx, `SELECT p.data FROM collab_spawn p JOIN collab_space s ON json_extract(p.data,'$.space_id')=s.id
	WHERE json_extract(s.data,'$.owner_id')=? AND json_extract(s.data,'$.deleted_at') IS NULL
	AND json_extract(p.data,'$.state')='pending' ORDER BY p.id`, c.auth["subject"])
	if err != nil {
		return nil, err
	}
	out := []Object{}
	for _, sp := range items {
		if err := c.expireSpawn(sp); err != nil {
			return nil, err
		}
		if str(sp, "state") == "pending" {
			out = append(out, c.publicSpawn(sp))
		}
	}
	return Object{"items": out}, nil
}

func (c *collabCall) decideSpawn(s, sp Object) (Object, error) {
	b := c.body
	if str(b, "binding_hash") != str(sp, "binding_hash") {
		return nil, forbidden
	}
	if !enum("approve", "reject")(b["decision"]) {
		return nil, invalid
	}
	want := "approved"
	if str(b, "decision") == "reject" {
		want = "rejected"
	}
	if str(sp, "state") == want {
		return c.publicSpawn(sp), nil
	}
	if err := c.expireSpawn(sp); err != nil {
		return nil, err
	}
	if str(sp, "state") == "expired" {
		return nil, expired
	}
	if str(sp, "state") != "pending" || str(s, "state") == "finished" {
		return nil, conflict
	}
	sp["state"] = want
	c.space = s
	if want == "approved" {
		work, err := c.notice("spawn", c.publicSpawn(sp))
		if err != nil {
			return nil, err
		}
		sp["work_id"] = work["work_id"]
	}
	if err := collabSave(c.tx, spawns, str(sp, "spawn_id"), sp); err != nil {
		return nil, err
	}
	return c.publicSpawn(sp), nil
}

// The ticket is delivered only through authenticated Daemon work. Binding it
// to the approved work ID makes it useless for any other launch.
func (c *collabCall) ticket(sp Object) string {
	return collabSecret(c.secret, "approval", str(sp, "spawn_id"), str(sp, "binding_hash"), str(sp, "work_id"))
}

func (c *collabCall) checkSpawnTicket(sp Object) error {
	b := c.body
	if !id(b["daemon_instance_id"]) {
		return invalid
	}
	if str(sp, "daemon_id") != str(c.auth, "daemon_id") || !within(str(sp, "cwd"), obj(c.auth, "scope")) {
		return forbidden
	}
	if str(sp, "state") != "approved" || num(sp, "expires_at") <= c.now || str(b, "binding_hash") != str(sp, "binding_hash") ||
		str(b, "claim_id") != str(sp, "work_id") || !hmac.Equal([]byte(str(b, "approval_ticket")), []byte(c.ticket(sp))) {
		return forbidden
	}
	return nil
}

func (c *collabCall) consumeSpawn(sp Object) (Object, error) {
	b := c.body
	cl, err := collabGet(c.tx, claims, str(b, "claim_id"))
	if err == notFound {
		return nil, forbidden
	}
	if err != nil {
		return nil, err
	}
	if str(cl, "spawn_id") != str(sp, "spawn_id") || !c.controlsClaim(cl) {
		return nil, forbidden
	}
	space, err := collabGet(c.tx, spaces, str(sp, "space_id"))
	if err != nil {
		return nil, err
	}
	if str(space, "owner_id") != str(c.auth, "owner_id") {
		return nil, forbidden
	}
	if str(sp, "launch_state") != "not_started" {
		return spawnGrant(sp, false), nil
	}
	if str(space, "state") == "finished" {
		return nil, conflict
	}
	sp["launch_state"], sp["launch_id"], sp["daemon_instance_id"] = "claimed", randomCollabID(), b["daemon_instance_id"]
	if err := collabSave(c.tx, spawns, str(sp, "spawn_id"), sp); err != nil {
		return nil, err
	}
	cl["launch_id"], cl["daemon_instance_id"] = sp["launch_id"], sp["daemon_instance_id"]
	if err := collabSave(c.tx, claims, str(cl, "claim_id"), cl); err != nil {
		return nil, err
	}
	return spawnGrant(sp, true), nil
}

func spawnGrant(sp Object, granted bool) Object {
	outcome := "already_consumed"
	if granted {
		outcome = "granted"
	} else if str(sp, "launch_state") == "unknown" {
		outcome = "unknown"
	}
	return Object{"spawn_id": sp["spawn_id"], "claim_id": sp["work_id"], "launch_id": sp["launch_id"],
		"launch_state": sp["launch_state"], "grant_outcome": outcome}
}

func (c *collabCall) spawnClaimEvent(cl Object, kind string, e Object) error {
	sp, err := collabGet(c.tx, spawns, str(cl, "spawn_id"))
	if err != nil {
		return err
	}
	if str(sp, "launch_id") == "" || str(sp, "launch_id") != str(e, "launch_id") {
		return forbidden
	}
	switch kind {
	case "started", "bound":
		if !enum("claimed", "unknown", "started")(sp["launch_state"]) || !id(e["session_id"]) ||
			str(sp, "session_id") != "" && str(sp, "session_id") != str(e, "session_id") {
			return conflict
		}
		sp["launch_state"], sp["session_id"], cl["state"] = "started", e["session_id"], "started"
		if kind == "bound" {
			w, err := collabGet(c.tx, workers, str(e, "worker_id"))
			if err != nil {
				return err
			}
			if str(w, "space_id") != str(sp, "space_id") || str(w, "session_id") != str(e, "session_id") ||
				str(w, "cwd") != str(sp, "cwd") || str(w, "state") != "attached" {
				return forbidden
			}
			sp["worker_id"], cl["state"] = w["worker_id"], "completed"
		}
	case "unknown", "failed":
		if !enum("claimed", "unknown", "started")(sp["launch_state"]) {
			return conflict
		}
		sp["launch_state"], cl["state"] = kind, kind
	default:
		return conflict
	}
	return collabSave(c.tx, spawns, str(sp, "spawn_id"), sp)
}
