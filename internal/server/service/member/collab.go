package member

import (
	"path/filepath"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *request) Authenticate() error {
	key := policy.CollabDigest([]byte(c.Secret))
	c.Auth = c.Registry[key]
	if c.Auth == nil {
		var err error
		c.Auth, err = dal.CollabGet(c.Tx, dal.Tokens, key)
		if err == model.NotFound {
			return model.Forbidden
		}
		if err != nil {
			return err
		}
		grant := c.Registry[jsonx.Str(c.Auth, "grant_id")]
		if grant == nil || jsonx.Str(grant, "role") != "daemon" || (jsonx.Has(grant, "expires_at") && jsonx.Num(grant, "expires_at") <= c.Now) ||
			jsonx.Str(grant, "daemon_id") != jsonx.Str(c.Auth, "daemon_id") || jsonx.Str(grant, "owner_id") != jsonx.Str(c.Auth, "owner_id") || jsonx.Str(grant, "subject") != jsonx.Str(c.Auth, "controller") ||
			!policy.Narrower(jsonx.Obj(c.Auth, "scope"), jsonx.Obj(grant, "scope")) {
			return model.Forbidden
		}
	}
	if jsonx.Has(c.Auth, "expires_at") && jsonx.Num(c.Auth, "expires_at") <= c.Now ||
		jsonx.Str(c.Auth, "role") == "worker" && jsonx.Str(c.Auth, "server_epoch") != c.Epoch {
		if c.Auth["attach_mode"] == collab.Cooperative {
			return collab.StaleCooperativeCredential
		}
		return model.Forbidden
	}
	if c.Auth["attach_mode"] == collab.Cooperative {
		return c.checkCooperativeToken(c.Auth, c.Route.Path == "spaces/:space/workers/:worker/detach" ||
			(c.Route.Path == "spaces/:space/tasks/:task/reports" && jsonx.Str(c.Auth, "task_id") != ""))
	}
	if c.Auth["attach_mode"] == "controlled" {
		return c.checkControlledToken(c.Auth, c.Route.Path == "spaces/:space/attachments")
	}
	if jsonx.Str(c.Auth, "role") == "router" {
		return c.verifyRouter(c.Auth, false)
	}
	return nil
}

func (c *request) checkControlledToken(auth model.Object, allowAttach bool) error {
	w, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(auth, "subject"))
	epoch := jsonx.Num(auth, "membership_epoch")
	if err == model.NotFound && epoch == 1 {
		return nil
	}
	if err != nil {
		if err == model.NotFound {
			return model.Forbidden
		}
		return err
	}
	if w["attach_mode"] == collab.Cooperative {
		return model.Forbidden
	}
	current := policy.ControlledEpoch(w)
	if w["state"] == "detached" && allowAttach && jsonx.Str(auth, "task_id") == "" {
		current++
	}
	if current != epoch {
		return model.Forbidden
	}
	return nil
}

// Router credentials follow a single current claim and its authorization epoch.
func (c *request) authorizedRouterClaim(auth model.Object, allowRecovery bool) (model.Object, error) {
	space, err := dal.CollabGet(c.Tx, dal.Spaces, jsonx.Str(auth, "space_id"))
	if err == model.NotFound {
		return nil, model.Forbidden
	}
	if err != nil {
		return nil, err
	}
	if jsonx.Str(space, "owner_id") != jsonx.Str(auth, "owner_id") || jsonx.Str(space, "daemon_id") != jsonx.Str(auth, "daemon_id") {
		return nil, model.Forbidden
	}
	claim, err := c.Dependencies.LatestRouterClaim(jsonx.Str(space, "space_id"))
	if err != nil {
		return nil, err
	}
	if claim == nil || claim["rewake_required"] == true || jsonx.Str(claim, "claim_id") != jsonx.Str(auth, "claim_id") ||
		!policy.ClaimController(claim, auth, jsonx.Str(auth, "grant_id")) {
		return nil, model.Forbidden
	}
	active := jsonx.Enum("awaiting_attach", "ready", "running", "waiting_user")(space["state"]) &&
		jsonx.Enum("claimed", "started")(claim["state"])
	// A verified Router can still communicate while Worker execution is uncertain.
	active = active || space["state"] == "unknown" && claim["state"] == "started" && protocol.ValidID(claim["session_id"])
	// The owner Daemon may provision a credential in the new host's
	// environment. Requests made with it still require an active claim.
	recovering := allowRecovery && jsonx.Str(space, "state") != "finished" &&
		jsonx.Str(claim, "state") == "unknown" && protocol.ValidID(claim["session_id"])
	if active || recovering {
		return claim, nil
	}
	return nil, model.Forbidden
}

func (c *request) verifyRouter(auth model.Object, allowRecovery bool) error {
	claim, err := c.authorizedRouterClaim(auth, allowRecovery)
	if err != nil {
		return err
	}
	if policy.RouterEpoch(auth) != policy.RouterEpoch(claim) ||
		jsonx.Str(auth, "session_id") != "" && jsonx.Str(auth, "session_id") != jsonx.Str(claim, "session_id") {
		return model.Forbidden
	}
	return nil
}

func (c *request) ControlsClaim(claim model.Object) bool {
	return policy.ClaimController(claim, c.Auth, policy.CollabDigest([]byte(c.Secret)))
}

// The request record stores only the nonce. The authenticated controller can
// replay delivery without keeping a recoverable bearer in SQLite.
func (c *request) DeliverToken(out model.Object) (model.Object, error) {
	value := policy.CollabSecret(c.Secret, "token", jsonx.Str(out, "nonce"))
	record, err := dal.CollabGet(c.Tx, dal.Tokens, policy.CollabDigest([]byte(value)))
	if err != nil {
		return nil, err
	}
	if jsonx.Num(record, "expires_at") <= c.Now || jsonx.Str(record, "role") == "worker" && jsonx.Str(record, "server_epoch") != c.Epoch {
		return nil, model.Forbidden
	}
	if record["attach_mode"] == collab.Cooperative {
		if err := c.checkCooperativeToken(record, jsonx.Str(record, "task_id") != ""); err != nil {
			return nil, err
		}
	}
	if record["attach_mode"] == "controlled" {
		if err := c.checkControlledToken(record, true); err != nil {
			return nil, err
		}
	}
	if jsonx.Str(record, "role") == "router" {
		if err := c.verifyRouter(record, record["router_recovery"] == true); err != nil {
			return nil, err
		}
	}
	delete(out, "nonce")
	out["token"] = value
	return out, nil
}

func (c *request) Issue() (model.Object, error) {
	b := c.Body
	for _, field := range []string{"subject", "commands", "grant_id", "owner_id", "expires_at"} {
		if jsonx.Has(b, field) {
			return nil, model.Forbidden
		}
	}
	role, space, session := jsonx.Str(b, "role"), jsonx.Str(b, "space_id"), jsonx.Str(b, "session_id")
	if jsonx.Has(b, "router_recovery") && (role != "router" || b["router_recovery"] != true) {
		return nil, model.Invalid
	}
	daemon, owner := jsonx.Str(c.Auth, "daemon_id"), jsonx.Str(c.Auth, "owner_id")
	auth := model.Object{"role": role, "daemon_id": daemon, "owner_id": owner, "space_id": space,
		"grant_id": policy.CollabDigest([]byte(c.Secret)), "controller": c.Auth["subject"], "expires_at": c.Now + collab.CollabTTL.Milliseconds()}
	if role == "worker" {
		auth["server_epoch"] = c.Epoch
	}
	switch {
	case jsonx.Has(b, "attach_mode") && b["attach_mode"] != collab.Cooperative:
		return nil, model.Invalid
	case role == "worker" && space == "":
		if !protocol.ValidID(session) || !protocol.ValidID(b["create_request"]) || !policy.CollabScope(b["scope"]) {
			return nil, model.Invalid
		}
		scope := jsonx.Obj(b, "scope")
		if !policy.Narrower(scope, jsonx.Obj(c.Auth, "scope")) || !policy.Within(jsonx.Str(b, "cwd"), scope) {
			return nil, model.Forbidden
		}
		auth["scope"], auth["create_request"], auth["cwd"], auth["session_id"] = scope, b["create_request"], filepath.Clean(jsonx.Str(b, "cwd")), session
		auth["subject"] = policy.CollabWorkerSubject(daemon, owner, session, "")
	case role == "worker" || role == "router":
		s, err := dal.CollabGet(c.Tx, dal.Spaces, space)
		if err != nil {
			return nil, err
		}
		if jsonx.Str(s, "daemon_id") != daemon || jsonx.Str(s, "owner_id") != owner || !policy.Narrower(jsonx.Obj(s, "scope"), jsonx.Obj(c.Auth, "scope")) {
			return nil, model.Forbidden
		}
		if jsonx.Has(b, "scope") {
			return nil, model.Forbidden
		}
		auth["scope"] = s["scope"]
		if b["attach_mode"] == collab.Cooperative {
			if role != "worker" {
				return nil, model.Forbidden
			}
			if err := c.cooperativeCredential(auth); err != nil {
				return nil, err
			}
			break
		}
		if role == "worker" {
			if err := c.bindControlledWorker(auth, session); err != nil {
				return nil, err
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
			if session := jsonx.Str(claim, "session_id"); session != "" {
				auth["session_id"] = session
			}
			if epoch := policy.RouterEpoch(claim); epoch != 0 {
				auth["router_epoch"] = epoch
			}
		}
	default:
		return nil, model.Forbidden
	}
	if d := jsonx.Str(b, "daemon_id"); d != "" && d != daemon {
		return nil, model.Forbidden
	}
	if auth["attach_mode"] != collab.Cooperative {
		auth["commands"] = tokenCommands(auth, b)
	}
	nonce := policy.RandomCollabID()
	value := policy.CollabSecret(c.Secret, "token", nonce)
	if err := dal.CollabSave(c.Tx, dal.Tokens, policy.CollabDigest([]byte(value)), auth); err != nil {
		return nil, err
	}
	out := model.Object{"nonce": nonce, "expires_at": auth["expires_at"]}
	if auth["attach_mode"] == collab.Cooperative {
		out["server_epoch"] = c.Epoch
	}
	return out, nil
}

func (c *request) bindControlledWorker(auth model.Object, session string) error {
	b := c.Body
	daemon, owner, space := jsonx.Str(auth, "daemon_id"), jsonx.Str(auth, "owner_id"), jsonx.Str(auth, "space_id")
	if !protocol.ValidID(session) || !policy.Within(jsonx.Str(b, "cwd"), jsonx.Obj(auth, "scope")) || (!protocol.ValidHash(b["attach_proof_hash"]) && (jsonx.Str(b, "task_id") == "" || jsonx.Has(b, "attach_proof_hash"))) {
		return model.Forbidden
	}
	auth["subject"] = policy.CollabWorkerSubject(daemon, owner, session, space)
	w, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(auth, "subject"))
	if err != nil && err != model.NotFound {
		return err
	}
	if w["attach_mode"] == collab.Cooperative {
		return model.Forbidden
	}
	epoch := policy.ControlledEpoch(w)
	if w["state"] == "detached" && jsonx.Str(b, "task_id") == "" {
		epoch++
	}
	if jsonx.Has(b, "membership_epoch") && jsonx.Num(b, "membership_epoch") != epoch {
		return model.Forbidden
	}
	auth["attach_mode"], auth["membership_epoch"] = "controlled", epoch
	auth["session_id"], auth["cwd"], auth["attach_proof_hash"] = session, filepath.Clean(jsonx.Str(b, "cwd")), b["attach_proof_hash"]
	name, err := c.SafeCollabName(jsonx.Str(b, "session_name"))
	if err != nil {
		return err
	}
	if name != "" {
		auth["session_name"] = name
	}
	if tid := jsonx.Str(b, "task_id"); tid != "" {
		task, err := dal.CollabGet(c.Tx, dal.Tasks, tid)
		if err != nil {
			return err
		}
		if policy.ControlledEpoch(task) != epoch || jsonx.Str(task, "space_id") != space || jsonx.Str(task, "worker_id") != jsonx.Str(auth, "subject") || jsonx.Str(task, "session_id") != session || jsonx.Str(task, "claim_id") == "" || jsonx.Str(task, "claim_id") != jsonx.Str(b, "claim_id") {
			return model.Forbidden
		}
		claim, err := dal.CollabGet(c.Tx, dal.Claims, jsonx.Str(b, "claim_id"))
		if err != nil {
			return err
		}
		if !c.ControlsClaim(claim) {
			return model.Forbidden
		}
		// A daemon recovering a durable result can reuse the prior proof hash
		// for this exact task binding after the native Worker has exited.
		if !jsonx.Has(b, "attach_proof_hash") {
			var proof string
			err := dal.ControlledAttachProof(c.Tx, tid, b["claim_id"], auth["grant_id"], auth["cwd"]).Scan(&proof)
			if dal.IsMissing(err) {
				return model.Forbidden
			}
			if err != nil {
				return err
			}
			auth["attach_proof_hash"] = proof
		}
		auth["task_id"], auth["claim_id"], auth["scope"] = tid, b["claim_id"], task["scope"]
	}

	return nil
}

func (c *request) Claim() (model.Object, error) {
	b := c.Body
	daemon := jsonx.Str(c.Auth, "daemon_id")
	if jsonx.Str(b, "daemon_id") != daemon {
		return nil, model.Forbidden
	}
	if !protocol.ValidID(b["work_id"]) {
		return nil, model.Invalid
	}
	key := jsonx.Str(b, "work_id")
	item, err := c.NoticeEvent(key)
	if err != nil {
		return nil, err
	}
	if jsonx.Str(item, "daemon_id") != daemon {
		return nil, model.Forbidden
	}
	space := jsonx.Str(item, "space_id")
	c.Space, err = dal.CollabGet(c.Tx, dal.Spaces, space)
	if err != nil {
		return nil, err
	}
	if jsonx.Str(c.Space, "owner_id") != jsonx.Str(c.Auth, "owner_id") || !policy.Narrower(jsonx.Obj(c.Space, "scope"), jsonx.Obj(c.Auth, "scope")) {
		return nil, model.Forbidden
	}
	prior, err := dal.CollabGet(c.Tx, dal.Claims, key)
	if err == nil {
		if !c.ControlsClaim(prior) {
			return nil, model.Conflict
		}
		if err := c.Dependencies.CheckTaskClaimStart(prior); err != nil {
			return nil, err
		}
		return policy.PublicClaim(prior), nil
	}
	if err != model.NotFound {
		return nil, err
	}
	caps, err := c.controlledCapabilities()
	if err != nil {
		return nil, err
	}
	kind := jsonx.Str(item, "kind")
	cl := model.Object{"claim_id": key, "work_id": key, "kind": kind, "space_id": space, "daemon_id": daemon, "scope": c.Space["scope"], "state": "claimed", "controller": c.Auth["subject"], "controller_grant": policy.CollabDigest([]byte(c.Secret)), "owner_id": c.Auth["owner_id"], "work": item}
	hostMode := jsonx.Str(caps, "host_mode")
	if hostMode == "" {
		hostMode = "unknown"
	}
	cl["host_mode"] = hostMode
	switch kind {
	case "wake":
		if jsonx.Str(c.Space, "state") != "ready" || !policy.CollabCapabilities(caps, "resume", "orphan_reconcile") {
			return nil, model.NotReady
		}
		prior, err := c.Dependencies.LatestRouterClaim(jsonx.Str(c.Space, "space_id"))
		if err != nil {
			return nil, err
		}
		if item["notification_only"] == true || jsonx.Str(item, "previous_claim_id") != jsonx.Str(prior, "claim_id") ||
			prior != nil && jsonx.Str(prior, "state") != "completed" {
			return nil, model.NotReady
		}
		if prior != nil {
			cl["router_epoch"] = policy.RouterEpoch(prior) + 1
		}
		if session := jsonx.Str(item, "session_id"); session != "" {
			cl["session_id"] = session
		}
		var active int
		if err := dal.ActiveDaemonSpaces(c.Tx, daemon).Scan(&active); err != nil {
			return nil, err
		}
		if active >= 3 {
			return nil, model.NotReady
		}
		if err := c.Dependencies.SaveSpace("running"); err != nil {
			return nil, err
		}
	case "task":
		if err := c.claimControlledTask(cl, item, caps); err != nil {
			return nil, err
		}
	case "spawn":
		sp, err := dal.CollabGet(c.Tx, dal.Spawns, jsonx.Str(item, "spawn_id"))
		if err != nil {
			return nil, err
		}
		if !policy.HasControlledAgentType(caps, jsonx.Str(sp, "tool")) || jsonx.Str(sp, "state") != "approved" || jsonx.Num(sp, "expires_at") <= c.Now || !policy.CollabCapabilities(caps, "background_spawn", "orphan_reconcile") || jsonx.Str(c.Space, "state") == "finished" {
			return nil, model.NotReady
		}
		cl["spawn_id"] = sp["spawn_id"]
	default:
		return nil, model.NotReady
	}
	if err := dal.CollabSave(c.Tx, dal.Claims, key, cl); err != nil {
		return nil, err
	}
	return policy.PublicClaim(cl), nil
}

func (c *request) claimControlledTask(cl, item, caps model.Object) error {
	b := c.Body
	t, err := dal.CollabGet(c.Tx, dal.Tasks, jsonx.Str(jsonx.Obj(item, "task"), "task_id"))
	if err != nil {
		return err
	}
	w, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(t, "worker_id"))
	if err != nil {
		return err
	}
	if t["execution_mode"] == collab.Cooperative || w["attach_mode"] == collab.Cooperative {
		return collab.CapabilityUnavailable
	}
	if !policy.HasControlledAgentType(caps, jsonx.Str(w, "tool")) {
		return model.NotReady
	}
	if t["cancel_requested"] == true && b["revoked_before_start"] == true {
		if jsonx.Str(t, "state") != "accepted" || jsonx.Str(t, "claim_id") != "" {
			return model.Conflict
		}
		t["state"], t["queued"], t["revoked_before_start"] = "cancelled", false, true
		t["finished_at"] = c.Now
		cl["task_id"], cl["state"] = t["task_id"], "completed"
		return dal.CollabSave(c.Tx, dal.Tasks, jsonx.Str(t, "task_id"), t)
	}
	if jsonx.Str(t, "state") != "accepted" || t["cancel_requested"] == true || b["revoked_before_start"] == true || jsonx.Str(w, "state") != "attached" ||
		jsonx.Has(t, "membership_epoch") && policy.ControlledEpoch(t) != policy.ControlledEpoch(w) ||
		!jsonx.Enum("ready", "running")(c.Space["state"]) || !policy.CollabCapabilities(caps, "bind_existing", "input_busy", "exclusive_turn", "orphan_reconcile") {
		return model.NotReady
	}
	if b["input_busy"] != false || b["exclusive_turn"] != true || jsonx.Str(b, "session_id") != jsonx.Str(w, "session_id") {
		return model.NotReady
	}
	var active bool
	if err := dal.HasWorkerClaim(c.Tx, w["worker_id"]).Scan(&active); err != nil {
		return err
	}
	if active {
		return model.Conflict
	}
	t["claim_id"], t["queued"], t["session_id"] = cl["claim_id"], false, w["session_id"]
	t["host_mode"], t["membership_epoch"] = cl["host_mode"], policy.ControlledEpoch(w)
	cl["task_id"], cl["scope"], cl["session_id"] = t["task_id"], t["scope"], w["session_id"]
	if err := c.Dependencies.SaveSpace("running"); err != nil {
		return err
	}
	return dal.CollabSave(c.Tx, dal.Tasks, jsonx.Str(t, "task_id"), t)
}

func (c *request) NoticeEvent(key string) (model.Object, error) {
	var raw []byte
	err := dal.EventData(c.Tx, "notice:"+key).Scan(&raw)
	if dal.IsMissing(err) {
		return nil, model.NotFound
	}
	if err != nil {
		return nil, err
	}
	return dal.CollabObject(raw)
}

func (c *request) ClaimEvent() (model.Object, error) {
	key := c.Params["claim"]
	cl, err := dal.CollabGet(c.Tx, dal.Claims, key)
	if err != nil {
		return nil, err
	}
	if !c.ControlsClaim(cl) {
		return nil, model.Forbidden
	}
	space := jsonx.Str(cl, "space_id")
	c.Space, err = dal.CollabGet(c.Tx, dal.Spaces, space)
	if err != nil {
		return nil, err
	}
	if jsonx.Str(c.Space, "owner_id") != jsonx.Str(c.Auth, "owner_id") || !policy.Narrower(jsonx.Obj(c.Space, "scope"), jsonx.Obj(c.Auth, "scope")) {
		return nil, model.Forbidden
	}
	b := c.Body
	kind := jsonx.Str(b, "kind")
	if !jsonx.Integer(1, 1<<62)(b["seq"]) || !jsonx.Enum("started", "bound", "stopped", "unknown", "failed", "resumed", "cancel_ack", "reconcile")(kind) {
		return nil, model.Invalid
	}
	data := model.Object{"kind": kind}
	if jsonx.Has(b, "evidence") {
		data["evidence"] = b["evidence"]
	}
	seq := jsonx.Num(b, "seq")
	stream := "claim:" + key
	var previous int64
	if err := dal.LastEventSequence(c.Tx, stream).Scan(&previous); err != nil {
		return nil, err
	}
	if seq <= previous {
		return c.Dependencies.Event(stream, kind, space, seq, data)
	}
	if kind == "stopped" && jsonx.Str(cl, "kind") == "task" && jsonx.Str(cl, "state") == "completed" {
		var prior string
		err := dal.StoppedEvent(c.Tx, stream).Scan(&prior)
		if err == nil {
			if prior == string(protocol.JSONBytes(data)) {
				return model.Object{"last_seq": previous}, nil
			}
			return nil, model.EventConflict
		}
		if !dal.IsMissing(err) {
			return nil, err
		}
	}
	reconcileStoppedRouter := kind == "reconcile" && jsonx.Str(cl, "kind") == "wake" &&
		jsonx.Str(cl, "state") == "completed" && jsonx.Str(c.Space, "state") == "unknown"
	if jsonx.Str(c.Space, "state") == "finished" && !(jsonx.Str(cl, "kind") == "task" && kind == "stopped") || jsonx.Str(cl, "state") == "failed" ||
		jsonx.Str(cl, "state") == "completed" && !reconcileStoppedRouter && !(jsonx.Str(cl, "kind") == "task" && kind == "stopped") {
		return nil, model.Conflict
	}
	switch jsonx.Str(cl, "kind") {
	case "task":
		err = c.Dependencies.TaskClaimEvent(cl, kind, jsonx.Obj(b, "evidence"))
	case "spawn":
		err = c.spawnClaimEvent(cl, kind, jsonx.Obj(b, "evidence"))
	case "wake":
		err = c.Dependencies.RouterClaimEvent(cl, kind, jsonx.Obj(b, "evidence"))
	}
	if err != nil {
		return nil, err
	}
	if err := dal.CollabSave(c.Tx, dal.Claims, key, cl); err != nil {
		return nil, err
	}
	return c.Dependencies.Event(stream, kind, space, seq, data)
}
