package member

import (
	"context"

	"connie/internal/pkg/textnorm"
	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *Request) UserDaemonBinding(owner string) (model.Object, error) {
	var binding model.Object
	var key string
	for _, grant := range c.Registry {
		if wirejson.Str(grant, "role") != "daemon" || wirejson.Str(grant, "owner_id") != owner ||
			wirejson.Has(grant, "expires_at") && wirejson.Num(grant, "expires_at") <= c.Now {
			continue
		}
		// jsonBytes serializes object keys deterministically and preserves array order.
		candidate := string(wirejson.JSONBytes([]any{grant["daemon_id"], grant["scope"]}))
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

func (c *Request) UserWorkers(space string) (model.Object, error) {
	workers, err := c.userWorkers(space, "")
	return model.Object{"workers": workers}, err
}

// Keep candidate text within the authorized space. Choose the newest bound
// role, then prefer a running task title over a queued one.
func (c *Request) userWorkers(space, workerID string) ([]model.Object, error) {
	workers, err := dal.ProjectedWorkers(c.Tx, space, workerID)
	if err != nil {
		return nil, err
	}
	candidates := make([]model.Object, 0, len(workers))
	for _, worker := range workers {
		candidates = append(candidates, collab.PublicFields(worker, "session_name", "display_name", "role", "title", "cwd"))
	}
	// Check credentials against the full path before taking its basename.
	if err := c.Dependencies.RedactUserText(context.Background(), model.Object{"names": candidates}, c.Tx.QueryContext); err != nil {
		return nil, err
	}
	for i, worker := range workers {
		out := collab.PublicFields(worker, "worker_id", "space_id", "tool", "state", "attach_mode", "last_seen_at")
		out["session_name"] = collab.WorkerSessionName(worker, candidates[i])
		out["display_name"] = out["session_name"]
		if !wirejson.Enum("attached", "detaching", "detached")(out["state"]) {
			out["state"] = "unknown"
		}
		out["activity_state"] = "offline"
		if wirejson.Enum("attached", "detaching")(out["state"]) {
			state, reason := c.Activity(wirejson.Str(worker, "daemon_id"))
			out["activity_state"] = state
			if reason != "" {
				out["activity_reason"] = reason
			}
		}
		workers[i] = out
	}
	return workers, nil
}

func (c *Request) SafeCollabName(value string) (string, error) {
	if value = collab.CleanCollabName(value); value == "" {
		return "", nil
	}
	candidate := model.Object{"session_name": value}
	err := c.Dependencies.RedactUserText(context.Background(), candidate, c.Tx.QueryContext)
	return collab.CleanCollabName(wirejson.Str(candidate, "session_name")), err
}

func (c *Request) RequestedMemberName() (string, error) {
	name, ok := textnorm.NormalizeDisplayName(c.Body["session_name"])
	if !ok {
		return "", collab.InvalidDisplayName
	}
	if !wirejson.Shape(c.Body, map[string]wirejson.Rule{"request_id": wirejson.ID, "session_name": wirejson.Text}, nil) {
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

func (c *Request) UserWorkerOperation() (model.Object, error) {
	key, space := c.Params["worker"], c.Params["space"]
	w, err := dal.CollabGet(c.Tx, dal.Workers, key)
	if err != nil {
		return nil, err
	}
	if wirejson.Str(w, "space_id") != space {
		return nil, model.Forbidden
	}
	if c.Route.Path == model.RenameWorkerRoute {
		name, err := c.RequestedMemberName()
		if err != nil {
			return nil, err
		}
		if wirejson.Has(w, "removed_at") {
			return nil, model.NotFound
		}
		if w["attach_mode"] == collab.Cooperative && !wirejson.Has(w, "registration_name_hash") {
			w["registration_name_hash"] = collab.CollabDigest([]byte(textnorm.NFC(wirejson.Str(w, "display_name"))))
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
	if !wirejson.Shape(c.Body, map[string]wirejson.Rule{"request_id": wirejson.ID}, nil) {
		return nil, model.Invalid
	}
	return c.deleteWorker(w)
}

func (c *Request) deleteWorker(w model.Object) (model.Object, error) {
	key, space := wirejson.Str(w, "worker_id"), c.Params["space"]
	response := model.Object{"worker_id": key, "deleted": true}
	if wirejson.Has(w, "removed_at") {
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
	name := wirejson.Str(projected[0], "session_name")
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
	w["state"], w["removed_at"], w["membership_epoch"] = "detached", c.Now, collab.ControlledEpoch(w)+1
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
		"target_role": "router", "notification_only": true, "delivery_state": "queued", "worker_id": key,
		"text": "成员「" + name + "」（worker_id: " + key + "）已从项目删除。",
	})
	return response, err
}
