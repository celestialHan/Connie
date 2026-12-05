package member

import (
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *Request) Authenticate() error {
	key := collab.CollabDigest([]byte(c.Secret))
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
		grant := c.Registry[wirejson.Str(c.Auth, "grant_id")]
		if grant == nil || wirejson.Str(grant, "role") != "daemon" || (wirejson.Has(grant, "expires_at") && wirejson.Num(grant, "expires_at") <= c.Now) ||
			wirejson.Str(grant, "daemon_id") != wirejson.Str(c.Auth, "daemon_id") || wirejson.Str(grant, "owner_id") != wirejson.Str(c.Auth, "owner_id") || wirejson.Str(grant, "subject") != wirejson.Str(c.Auth, "controller") ||
			!collab.Narrower(wirejson.Obj(c.Auth, "scope"), wirejson.Obj(grant, "scope")) {
			return model.Forbidden
		}
	}
	if wirejson.Has(c.Auth, "expires_at") && wirejson.Num(c.Auth, "expires_at") <= c.Now ||
		wirejson.Str(c.Auth, "role") == "worker" && wirejson.Str(c.Auth, "server_epoch") != c.Epoch {
		if c.Auth["attach_mode"] == collab.Cooperative {
			return collab.StaleCooperativeCredential
		}
		return model.Forbidden
	}
	if c.Auth["attach_mode"] == collab.Cooperative {
		return c.CheckCooperativeToken(c.Auth, c.Route.Path == "spaces/:space/workers/:worker/detach" ||
			(c.Route.Path == "spaces/:space/tasks/:task/reports" && wirejson.Str(c.Auth, "task_id") != ""))
	}
	if c.Auth["attach_mode"] == "controlled" {
		return c.CheckControlledToken(c.Auth, c.Route.Path == "spaces/:space/attachments")
	}
	if wirejson.Str(c.Auth, "role") == "router" {
		return c.VerifyRouter(c.Auth, false)
	}
	return nil
}

func (c *Request) CheckControlledToken(auth model.Object, allowAttach bool) error {
	w, err := dal.CollabGet(c.Tx, dal.Workers, wirejson.Str(auth, "subject"))
	epoch := wirejson.Num(auth, "membership_epoch")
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
	current := collab.ControlledEpoch(w)
	if w["state"] == "detached" && allowAttach && wirejson.Str(auth, "task_id") == "" {
		current++
	}
	if current != epoch {
		return model.Forbidden
	}
	return nil
}

// Router credentials follow a single current claim and its authorization epoch.
func (c *Request) AuthorizedRouterClaim(auth model.Object, allowRecovery bool) (model.Object, error) {
	space, err := dal.CollabGet(c.Tx, dal.Spaces, wirejson.Str(auth, "space_id"))
	if err == model.NotFound {
		return nil, model.Forbidden
	}
	if err != nil {
		return nil, err
	}
	if wirejson.Str(space, "owner_id") != wirejson.Str(auth, "owner_id") || wirejson.Str(space, "daemon_id") != wirejson.Str(auth, "daemon_id") {
		return nil, model.Forbidden
	}
	claim, err := c.Dependencies.LatestRouterClaim(wirejson.Str(space, "space_id"))
	if err != nil {
		return nil, err
	}
	if claim == nil || claim["rewake_required"] == true || wirejson.Str(claim, "claim_id") != wirejson.Str(auth, "claim_id") ||
		!collab.ClaimController(claim, auth, wirejson.Str(auth, "grant_id")) {
		return nil, model.Forbidden
	}
	active := wirejson.Enum("awaiting_attach", "ready", "running", "waiting_user")(space["state"]) &&
		wirejson.Enum("claimed", "started")(claim["state"])
	// A verified Router can still communicate while Worker execution is uncertain.
	active = active || space["state"] == "unknown" && claim["state"] == "started" && wirejson.ID(claim["session_id"])
	// The owner Daemon may provision a credential in the new host's
	// environment. Requests made with it still require an active claim.
	recovering := allowRecovery && wirejson.Str(space, "state") != "finished" &&
		wirejson.Str(claim, "state") == "unknown" && wirejson.ID(claim["session_id"])
	if active || recovering {
		return claim, nil
	}
	return nil, model.Forbidden
}

func (c *Request) VerifyRouter(auth model.Object, allowRecovery bool) error {
	claim, err := c.AuthorizedRouterClaim(auth, allowRecovery)
	if err != nil {
		return err
	}
	if collab.RouterEpoch(auth) != collab.RouterEpoch(claim) ||
		wirejson.Str(auth, "session_id") != "" && wirejson.Str(auth, "session_id") != wirejson.Str(claim, "session_id") {
		return model.Forbidden
	}
	return nil
}

func (c *Request) ControlsClaim(claim model.Object) bool {
	return collab.ClaimController(claim, c.Auth, collab.CollabDigest([]byte(c.Secret)))
}

// The request record stores only the nonce. The authenticated controller can
// replay delivery without keeping a recoverable bearer in SQLite.
func (c *Request) DeliverToken(out model.Object) (model.Object, error) {
	value := collab.CollabSecret(c.Secret, "token", wirejson.Str(out, "nonce"))
	record, err := dal.CollabGet(c.Tx, dal.Tokens, collab.CollabDigest([]byte(value)))
	if err != nil {
		return nil, err
	}
	if wirejson.Num(record, "expires_at") <= c.Now || wirejson.Str(record, "role") == "worker" && wirejson.Str(record, "server_epoch") != c.Epoch {
		return nil, model.Forbidden
	}
	if record["attach_mode"] == collab.Cooperative {
		if err := c.CheckCooperativeToken(record, wirejson.Str(record, "task_id") != ""); err != nil {
			return nil, err
		}
	}
	if record["attach_mode"] == "controlled" {
		if err := c.CheckControlledToken(record, true); err != nil {
			return nil, err
		}
	}
	if wirejson.Str(record, "role") == "router" {
		if err := c.VerifyRouter(record, record["router_recovery"] == true); err != nil {
			return nil, err
		}
	}
	delete(out, "nonce")
	out["token"] = value
	return out, nil
}

func (c *Request) Issue() (model.Object, error) {
	b := c.Body
	for _, field := range []string{"subject", "commands", "grant_id", "owner_id", "expires_at"} {
		if wirejson.Has(b, field) {
			return nil, model.Forbidden
		}
	}
	role, space, session := wirejson.Str(b, "role"), wirejson.Str(b, "space_id"), wirejson.Str(b, "session_id")
	if wirejson.Has(b, "router_recovery") && (role != "router" || b["router_recovery"] != true) {
		return nil, model.Invalid
	}
	daemon, owner := wirejson.Str(c.Auth, "daemon_id"), wirejson.Str(c.Auth, "owner_id")
	auth := model.Object{"role": role, "daemon_id": daemon, "owner_id": owner, "space_id": space,
		"grant_id": collab.CollabDigest([]byte(c.Secret)), "controller": c.Auth["subject"], "expires_at": c.Now + collab.CollabTTL.Milliseconds()}
	if role == "worker" {
		auth["server_epoch"] = c.Epoch
	}
	switch {
	case wirejson.Has(b, "attach_mode") && b["attach_mode"] != collab.Cooperative:
		return nil, model.Invalid
	case role == "worker" && space == "":
		if !wirejson.ID(session) || !wirejson.ID(b["create_request"]) || !collab.CollabScope(b["scope"]) {
			return nil, model.Invalid
		}
		scope := wirejson.Obj(b, "scope")
		if !collab.Narrower(scope, wirejson.Obj(c.Auth, "scope")) || !collab.Within(wirejson.Str(b, "cwd"), scope) {
			return nil, model.Forbidden
		}
		auth["scope"], auth["create_request"], auth["cwd"], auth["session_id"] = scope, b["create_request"], filepath.Clean(wirejson.Str(b, "cwd")), session
		auth["subject"] = collab.CollabWorkerSubject(daemon, owner, session, "")
	case role == "worker" || role == "router":
		s, err := dal.CollabGet(c.Tx, dal.Spaces, space)
		if err != nil {
			return nil, err
		}
		if wirejson.Str(s, "daemon_id") != daemon || wirejson.Str(s, "owner_id") != owner || !collab.Narrower(wirejson.Obj(s, "scope"), wirejson.Obj(c.Auth, "scope")) {
			return nil, model.Forbidden
		}
		if wirejson.Has(b, "scope") {
			return nil, model.Forbidden
		}
		auth["scope"] = s["scope"]
		if b["attach_mode"] == collab.Cooperative {
			if role != "worker" {
				return nil, model.Forbidden
			}
			if err := c.CooperativeCredential(auth); err != nil {
				return nil, err
			}
			break
		}
		if role == "worker" {
			if !wirejson.ID(session) || !collab.Within(wirejson.Str(b, "cwd"), wirejson.Obj(s, "scope")) || (!wirejson.Hash(b["attach_proof_hash"]) && (wirejson.Str(b, "task_id") == "" || wirejson.Has(b, "attach_proof_hash"))) {
				return nil, model.Forbidden
			}
			auth["subject"] = collab.CollabWorkerSubject(daemon, owner, session, space)
			w, err := dal.CollabGet(c.Tx, dal.Workers, wirejson.Str(auth, "subject"))
			if err != nil && err != model.NotFound {
				return nil, err
			}
			if w["attach_mode"] == collab.Cooperative {
				return nil, model.Forbidden
			}
			epoch := collab.ControlledEpoch(w)
			if w["state"] == "detached" && wirejson.Str(b, "task_id") == "" {
				epoch++
			}
			if wirejson.Has(b, "membership_epoch") && wirejson.Num(b, "membership_epoch") != epoch {
				return nil, model.Forbidden
			}
			auth["attach_mode"], auth["membership_epoch"] = "controlled", epoch
			auth["session_id"], auth["cwd"], auth["attach_proof_hash"] = session, filepath.Clean(wirejson.Str(b, "cwd")), b["attach_proof_hash"]
			name, err := c.SafeCollabName(wirejson.Str(b, "session_name"))
			if err != nil {
				return nil, err
			}
			if name != "" {
				auth["session_name"] = name
			}
			if tid := wirejson.Str(b, "task_id"); tid != "" {
				task, err := dal.CollabGet(c.Tx, dal.Tasks, tid)
				if err != nil {
					return nil, err
				}
				if collab.ControlledEpoch(task) != epoch || wirejson.Str(task, "space_id") != space || wirejson.Str(task, "worker_id") != wirejson.Str(auth, "subject") || wirejson.Str(task, "session_id") != session || wirejson.Str(task, "claim_id") == "" || wirejson.Str(task, "claim_id") != wirejson.Str(b, "claim_id") {
					return nil, model.Forbidden
				}
				claim, err := dal.CollabGet(c.Tx, dal.Claims, wirejson.Str(b, "claim_id"))
				if err != nil {
					return nil, err
				}
				if !c.ControlsClaim(claim) {
					return nil, model.Forbidden
				}
				// A daemon recovering a durable result can reuse the prior proof hash
				// for this exact task binding after the native Worker has exited.
				if !wirejson.Has(b, "attach_proof_hash") {
					var proof string
					err := dal.ControlledAttachProof(c.Tx, tid, b["claim_id"], auth["grant_id"], auth["cwd"]).Scan(&proof)
					if err == sql.ErrNoRows {
						return nil, model.Forbidden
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
			claim, err := c.AuthorizedRouterClaim(auth, recovery)
			if err != nil {
				return nil, err
			}
			if recovery {
				auth["router_recovery"] = true
			}
			if session := wirejson.Str(claim, "session_id"); session != "" {
				auth["session_id"] = session
			}
			if epoch := collab.RouterEpoch(claim); epoch != 0 {
				auth["router_epoch"] = epoch
			}
		}
	default:
		return nil, model.Forbidden
	}
	if d := wirejson.Str(b, "daemon_id"); d != "" && d != daemon {
		return nil, model.Forbidden
	}
	commands := []string{}
	for _, route := range c.Routes {
		if !slices.Contains(strings.Fields(route.Roles), role) {
			continue
		}
		if route.Path == "spaces/:space/workers/:worker/claims" {
			continue
		}
		if collab.WorkerInboxOperation(route.Path) {
			if space != "" && auth["attach_mode"] == "controlled" {
				commands = append(commands, route.Path)
			}
			continue
		}
		if route.Path == "wake" || space == "" && route.Path == "spaces" ||
			space != "" && strings.HasPrefix(route.Path, "spaces/:space") &&
				(role != "worker" || (wirejson.Str(auth, "task_id") != "") == strings.Contains(route.Path, ":task")) {
			commands = append(commands, route.Path)
		}
	}
	if role == "worker" && wirejson.Str(auth, "task_id") != "" && !wirejson.Has(b, "attach_proof_hash") {
		commands = []string{"spaces/:space/tasks/:task/reports"}
	}
	if auth["attach_mode"] != collab.Cooperative {
		auth["commands"] = commands
	}
	nonce := collab.RandomCollabID()
	value := collab.CollabSecret(c.Secret, "token", nonce)
	if err := dal.CollabSave(c.Tx, dal.Tokens, collab.CollabDigest([]byte(value)), auth); err != nil {
		return nil, err
	}
	out := model.Object{"nonce": nonce, "expires_at": auth["expires_at"]}
	if auth["attach_mode"] == collab.Cooperative {
		out["server_epoch"] = c.Epoch
	}
	return out, nil
}

func (c *Request) Claim() (model.Object, error) {
	b := c.Body
	daemon := wirejson.Str(c.Auth, "daemon_id")
	if wirejson.Str(b, "daemon_id") != daemon {
		return nil, model.Forbidden
	}
	if !wirejson.ID(b["work_id"]) {
		return nil, model.Invalid
	}
	key := wirejson.Str(b, "work_id")
	item, err := c.WorkItem(key)
	if err != nil {
		return nil, err
	}
	if wirejson.Str(item, "daemon_id") != daemon {
		return nil, model.Forbidden
	}
	space := wirejson.Str(item, "space_id")
	c.Space, err = dal.CollabGet(c.Tx, dal.Spaces, space)
	if err != nil {
		return nil, err
	}
	if wirejson.Str(c.Space, "owner_id") != wirejson.Str(c.Auth, "owner_id") || !collab.Narrower(wirejson.Obj(c.Space, "scope"), wirejson.Obj(c.Auth, "scope")) {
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
		return collab.PublicClaim(prior), nil
	}
	if err != model.NotFound {
		return nil, err
	}
	caps, err := dal.CollabGet(c.Tx, dal.Daemons, daemon)
	if err == model.NotFound {
		return nil, model.NotReady
	}
	if err != nil {
		return nil, err
	}
	if !slices.Contains(wirejson.List(caps, "tools"), "codex") {
		return nil, model.NotReady
	}
	kind := wirejson.Str(item, "kind")
	cl := model.Object{"claim_id": key, "work_id": key, "kind": kind, "space_id": space, "daemon_id": daemon, "scope": c.Space["scope"], "state": "claimed", "controller": c.Auth["subject"], "controller_grant": collab.CollabDigest([]byte(c.Secret)), "owner_id": c.Auth["owner_id"], "work": item}
	hostMode := wirejson.Str(caps, "host_mode")
	if hostMode == "" {
		hostMode = "unknown"
	}
	cl["host_mode"] = hostMode
	switch kind {
	case "wake":
		if wirejson.Str(c.Space, "state") != "ready" || !collab.CollabCapabilities(caps, "resume", "orphan_reconcile") {
			return nil, model.NotReady
		}
		prior, err := c.Dependencies.LatestRouterClaim(wirejson.Str(c.Space, "space_id"))
		if err != nil {
			return nil, err
		}
		if item["notification_only"] == true || wirejson.Str(item, "previous_claim_id") != wirejson.Str(prior, "claim_id") ||
			prior != nil && wirejson.Str(prior, "state") != "completed" {
			return nil, model.NotReady
		}
		if prior != nil {
			cl["router_epoch"] = collab.RouterEpoch(prior) + 1
		}
		if session := wirejson.Str(item, "session_id"); session != "" {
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
		t, err := dal.CollabGet(c.Tx, dal.Tasks, wirejson.Str(wirejson.Obj(item, "task"), "task_id"))
		if err != nil {
			return nil, err
		}
		w, err := dal.CollabGet(c.Tx, dal.Workers, wirejson.Str(t, "worker_id"))
		if err != nil {
			return nil, err
		}
		if t["execution_mode"] == collab.Cooperative || w["attach_mode"] == collab.Cooperative {
			return nil, collab.CapabilityUnavailable
		}
		if t["cancel_requested"] == true && b["revoked_before_start"] == true {
			if wirejson.Str(t, "state") != "accepted" || wirejson.Str(t, "claim_id") != "" {
				return nil, model.Conflict
			}
			t["state"], t["queued"], t["revoked_before_start"] = "cancelled", false, true
			t["finished_at"] = c.Now
			cl["task_id"], cl["state"] = t["task_id"], "completed"
			if err := dal.CollabSave(c.Tx, dal.Tasks, wirejson.Str(t, "task_id"), t); err != nil {
				return nil, err
			}
			break
		}
		if wirejson.Str(t, "state") != "accepted" || t["cancel_requested"] == true || b["revoked_before_start"] == true || wirejson.Str(w, "state") != "attached" ||
			wirejson.Has(t, "membership_epoch") && collab.ControlledEpoch(t) != collab.ControlledEpoch(w) ||
			!wirejson.Enum("ready", "running")(c.Space["state"]) || !collab.CollabCapabilities(caps, "bind_existing", "input_busy", "exclusive_turn", "orphan_reconcile") {
			return nil, model.NotReady
		}
		if b["input_busy"] != false || b["exclusive_turn"] != true || wirejson.Str(b, "session_id") != wirejson.Str(w, "session_id") {
			return nil, model.NotReady
		}
		var active bool
		if err := dal.HasWorkerClaim(c.Tx, w["worker_id"]).Scan(&active); err != nil {
			return nil, err
		}
		if active {
			return nil, model.Conflict
		}
		t["claim_id"], t["queued"], t["session_id"] = key, false, w["session_id"]
		t["host_mode"], t["membership_epoch"] = hostMode, collab.ControlledEpoch(w)
		cl["task_id"], cl["scope"], cl["session_id"] = t["task_id"], t["scope"], w["session_id"]
		if err := c.Dependencies.SaveSpace("running"); err != nil {
			return nil, err
		}
		if err := dal.CollabSave(c.Tx, dal.Tasks, wirejson.Str(t, "task_id"), t); err != nil {
			return nil, err
		}
	case "spawn":
		sp, err := dal.CollabGet(c.Tx, dal.Spawns, wirejson.Str(item, "spawn_id"))
		if err != nil {
			return nil, err
		}
		if wirejson.Str(sp, "state") != "approved" || wirejson.Num(sp, "expires_at") <= c.Now || !collab.CollabCapabilities(caps, "background_spawn", "orphan_reconcile") || wirejson.Str(c.Space, "state") == "finished" {
			return nil, model.NotReady
		}
		cl["spawn_id"] = sp["spawn_id"]
	default:
		return nil, model.NotReady
	}
	if err := dal.CollabSave(c.Tx, dal.Claims, key, cl); err != nil {
		return nil, err
	}
	return collab.PublicClaim(cl), nil
}

func (c *Request) WorkItem(key string) (model.Object, error) {
	var raw []byte
	err := dal.EventData(c.Tx, "notice:"+key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.NotFound
	}
	if err != nil {
		return nil, err
	}
	return dal.CollabObject(raw)
}

func (c *Request) ClaimEvent() (model.Object, error) {
	key := c.Params["claim"]
	cl, err := dal.CollabGet(c.Tx, dal.Claims, key)
	if err != nil {
		return nil, err
	}
	if !c.ControlsClaim(cl) {
		return nil, model.Forbidden
	}
	space := wirejson.Str(cl, "space_id")
	c.Space, err = dal.CollabGet(c.Tx, dal.Spaces, space)
	if err != nil {
		return nil, err
	}
	if wirejson.Str(c.Space, "owner_id") != wirejson.Str(c.Auth, "owner_id") || !collab.Narrower(wirejson.Obj(c.Space, "scope"), wirejson.Obj(c.Auth, "scope")) {
		return nil, model.Forbidden
	}
	b := c.Body
	kind := wirejson.Str(b, "kind")
	if !wirejson.Integer(1, 1<<62)(b["seq"]) || !wirejson.Enum("started", "bound", "stopped", "unknown", "failed", "resumed", "cancel_ack", "reconcile")(kind) {
		return nil, model.Invalid
	}
	data := model.Object{"kind": kind}
	if wirejson.Has(b, "evidence") {
		data["evidence"] = b["evidence"]
	}
	seq := wirejson.Num(b, "seq")
	stream := "claim:" + key
	var previous int64
	if err := dal.LastEventSequence(c.Tx, stream).Scan(&previous); err != nil {
		return nil, err
	}
	if seq <= previous {
		return c.Dependencies.Event(stream, kind, space, seq, data)
	}
	if kind == "stopped" && wirejson.Str(cl, "kind") == "task" && wirejson.Str(cl, "state") == "completed" {
		var prior string
		err := dal.StoppedEvent(c.Tx, stream).Scan(&prior)
		if err == nil {
			if prior == string(wirejson.JSONBytes(data)) {
				return model.Object{"last_seq": previous}, nil
			}
			return nil, model.EventConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	reconcileStoppedRouter := kind == "reconcile" && wirejson.Str(cl, "kind") == "wake" &&
		wirejson.Str(cl, "state") == "completed" && wirejson.Str(c.Space, "state") == "unknown"
	if wirejson.Str(c.Space, "state") == "finished" && !(wirejson.Str(cl, "kind") == "task" && kind == "stopped") || wirejson.Str(cl, "state") == "failed" ||
		wirejson.Str(cl, "state") == "completed" && !reconcileStoppedRouter && !(wirejson.Str(cl, "kind") == "task" && kind == "stopped") {
		return nil, model.Conflict
	}
	switch wirejson.Str(cl, "kind") {
	case "task":
		err = c.Dependencies.TaskClaimEvent(cl, kind, wirejson.Obj(b, "evidence"))
	case "spawn":
		err = c.SpawnClaimEvent(cl, kind, wirejson.Obj(b, "evidence"))
	case "wake":
		err = c.Dependencies.RouterClaimEvent(cl, kind, wirejson.Obj(b, "evidence"))
	}
	if err != nil {
		return nil, err
	}
	if err := dal.CollabSave(c.Tx, dal.Claims, key, cl); err != nil {
		return nil, err
	}
	return c.Dependencies.Event(stream, kind, space, seq, data)
}
