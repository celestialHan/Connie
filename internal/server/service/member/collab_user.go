package member

import (
	"context"

	"connie/internal/infra/jsonx"
	"connie/internal/infra/textnorm"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *request) UserDaemonBinding(owner string) (model.Object, error) {
	var binding model.Object
	var key string
	for _, grant := range c.Registry {
		if jsonx.Str(grant, "role") != "daemon" || jsonx.Str(grant, "owner_id") != owner ||
			jsonx.Has(grant, "expires_at") && jsonx.Num(grant, "expires_at") <= c.Now {
			continue
		}
		// jsonBytes serializes object keys deterministically and preserves array order.
		candidate := string(protocol.JSONBytes([]any{grant["daemon_id"], grant["scope"]}))
		if binding != nil && candidate != key {
			return nil, model.NotReady
		}
		binding, key = grant, candidate
	}
	if binding == nil {
		return nil, model.NotReady
	}
	return binding, nil
}

func (c *request) UserWorkers(space string) (model.Object, error) {
	workers, err := c.userWorkers(space, "")
	return model.Object{"workers": workers}, err
}

// Keep candidate text within the authorized space. Choose the newest bound
// role, then prefer a running task title over a queued one.
func (c *request) userWorkers(space, workerID string) ([]model.Object, error) {
	workers, err := dal.ProjectedWorkers(c.Tx, space, workerID)
	if err != nil {
		return nil, err
	}
	candidates := make([]model.Object, 0, len(workers))
	for _, worker := range workers {
		candidates = append(candidates, policy.PublicFields(worker, "session_name", "display_name", "role", "title", "cwd"))
	}
	// Check credentials against the full path before taking its basename.
	if err := c.Dependencies.RedactUserText(context.Background(), model.Object{"names": candidates}); err != nil {
		return nil, err
	}
	for i, worker := range workers {
		out := policy.PublicFields(worker, "worker_id", "space_id", "tool", "state", "attach_mode", "last_seen_at")
		out["session_name"] = policy.WorkerSessionName(worker, candidates[i])
		out["display_name"] = out["session_name"]
		if !jsonx.Enum("attached", "detaching", "detached")(out["state"]) {
			out["state"] = "unknown"
		}
		out["activity_state"] = "offline"
		if jsonx.Enum("attached", "detaching")(out["state"]) {
			state, reason := c.Activity(jsonx.Str(worker, "daemon_id"))
			out["activity_state"] = state
			if reason != "" {
				out["activity_reason"] = reason
			}
		}
		workers[i] = out
	}
	return workers, nil
}

func (c *request) SafeCollabName(value string) (string, error) {
	if value = policy.CleanCollabName(value); value == "" {
		return "", nil
	}
	candidate := model.Object{"session_name": value}
	err := c.Dependencies.RedactUserText(context.Background(), candidate)
	return policy.CleanCollabName(jsonx.Str(candidate, "session_name")), err
}

func (c *request) RequestedMemberName() (string, error) {
	name, ok := protocol.NormalizeDisplayName(c.Body["session_name"])
	if !ok {
		return "", collab.InvalidDisplayName
	}
	if !jsonx.Shape(c.Body, map[string]jsonx.Rule{"request_id": protocol.ValidID, "session_name": jsonx.Text}, nil) {
		return "", model.Invalid
	}
	name, err := c.SafeCollabName(name)
	if err != nil {
		return "", err
	}
	if name == "" {
		return "", collab.InvalidDisplayName
	}
	return name, nil
}

func (c *request) projectWorker() (model.Object, error) {
	key, space := c.Params["worker"], c.Params["space"]
	w, err := dal.CollabGet(c.Tx, dal.Workers, key)
	if err != nil {
		return nil, err
	}
	if jsonx.Str(w, "space_id") != space {
		return nil, model.Forbidden
	}
	return w, nil
}

func (c *request) RenameWorker() (model.Object, error) {
	w, err := c.projectWorker()
	if err != nil {
		return nil, err
	}
	key, space := c.Params["worker"], c.Params["space"]
	name, err := c.RequestedMemberName()
	if err != nil {
		return nil, err
	}
	if jsonx.Has(w, "removed_at") {
		return nil, model.NotFound
	}
	if w["attach_mode"] == collab.Cooperative && !jsonx.Has(w, "registration_name_hash") {
		w["registration_name_hash"] = policy.CollabDigest([]byte(textnorm.NFC(jsonx.Str(w, "display_name"))))
	}
	w["session_name"], w["display_name"] = name, name
	if err := dal.CollabSave(c.Tx, dal.Workers, key, w); err != nil {
		return nil, err
	}
	projected, err := c.userWorkers(space, key)
	if err != nil {
		return nil, err
	}
	if len(projected) == 0 {
		return nil, model.NotFound
	}
	return projected[0], nil
}

func (c *request) DeleteWorker() (model.Object, error) {
	w, err := c.projectWorker()
	if err != nil {
		return nil, err
	}
	if !jsonx.Shape(c.Body, map[string]jsonx.Rule{"request_id": protocol.ValidID}, nil) {
		return nil, model.Invalid
	}
	return c.deleteWorker(w)
}

func (c *request) deleteWorker(w model.Object) (model.Object, error) {
	key, space := jsonx.Str(w, "worker_id"), c.Params["space"]
	response := model.Object{"worker_id": key, "deleted": true}
	if jsonx.Has(w, "removed_at") {
		return response, nil
	}
	active, err := c.InFlight(key)
	if err != nil {
		return nil, err
	}
	var launching bool
	if err := dal.HasUnsettledSpawns(c.Tx, space).Scan(&launching); err != nil {
		return nil, err
	}
	if active != 0 || launching {
		return nil, model.NotReady
	}
	projected, err := c.userWorkers(space, key)
	if err != nil {
		return nil, err
	}
	if len(projected) == 0 {
		return nil, model.NotFound
	}
	name := jsonx.Str(projected[0], "session_name")
	if w["attach_mode"] == collab.Cooperative {
		if err := c.Dependencies.CancelCooperativeQueue(w); err != nil {
			return nil, err
		}
	}
	if _, err := dal.CancelUnclaimedControlledWorkerTasks(c.Tx, c.Now, space, key); err != nil {
		return nil, err
	}
	if _, err := dal.RejectUnstartedWorkerSpawns(c.Tx, space, key); err != nil {
		return nil, err
	}
	w["state"], w["removed_at"], w["membership_epoch"] = "detached", c.Now, policy.ControlledEpoch(w)+1
	if err := dal.CollabSave(c.Tx, dal.Workers, key, w); err != nil {
		return nil, err
	}
	if err := c.Dependencies.SettleSpace(); err != nil {
		return nil, err
	}
	// Use the same Router wake path as a user message when a claim can start.
	if c.Space["state"] == "ready" {
		if err := c.Dependencies.QueueIdleRouterWake(); err != nil {
			return nil, err
		}
	}
	_, err = c.Dependencies.Notice(model.WorkerRemovedNotice, model.Object{
		"target_role": "router", "notification_only": true, "delivery_state": "queued",
		"worker_id": key, "session_name": name,
	})
	return response, err
}
