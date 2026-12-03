package member

import (
	"crypto/hmac"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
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
