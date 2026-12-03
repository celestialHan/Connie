package member

import (
	"context"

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

// Keep candidate text within the authorized space. Choose the newest bound
// role, then prefer a running task title over a queued one.
func (c *Request) UserWorkers(space string) (model.Object, error) {
	workers, err := dal.ProjectedWorkers(c.Tx, space, space, space)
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
	return model.Object{"workers": workers}, nil
}

func (c *Request) SafeCollabName(value string) (string, error) {
	if value = collab.CleanCollabName(value); value == "" {
		return "", nil
	}
	candidate := model.Object{"session_name": value}
	err := c.Dependencies.RedactUserText(context.Background(), candidate, c.Tx.QueryContext)
	return collab.CleanCollabName(wirejson.Str(candidate, "session_name")), err
}
