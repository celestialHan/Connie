package coordination

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"connie/internal/infra/jsonx"
	"connie/internal/infra/textnorm"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *request) authorizePath() error {
	role, space := jsonx.Str(c.Auth, "role"), c.Params["space"]
	if v := c.Params["daemon"]; v != "" && v != jsonx.Str(c.Auth, "daemon_id") {
		return model.Forbidden
	}
	if space == "" {
		if role == "worker" && c.Route.Path == "spaces" && jsonx.Str(c.Auth, "create_request") == "" {
			return model.Forbidden
		}
		return nil
	}
	if role == "user" {
		return c.AuthorizeUserSpace(space)
	}
	if role != "daemon" && space != jsonx.Str(c.Auth, "space_id") {
		return model.Forbidden
	}
	var err error
	if role == "daemon" && c.Route.Path == model.CooperativeMembershipRoute {
		// A former member may need to verify detachment before re-registering.
		c.Space, err = dal.CollabRecord(c.Tx, dal.Spaces, space)
	} else {
		c.Space, err = dal.CollabGet(c.Tx, dal.Spaces, space)
	}
	if err != nil {
		return err
	}
	if jsonx.Str(c.Space, "daemon_id") != jsonx.Str(c.Auth, "daemon_id") {
		return model.Forbidden
	}
	if role == "daemon" && (c.Space["owner_id"] != c.Auth["owner_id"] || !policy.Narrower(jsonx.Obj(c.Space, "scope"), jsonx.Obj(c.Auth, "scope"))) {
		return model.Forbidden
	}
	if key := c.Params["task"]; key != "" {
		if bound := jsonx.Str(c.Auth, "task_id"); bound != "" && bound != key {
			return model.Forbidden
		}
		c.Task, err = dal.CollabGet(c.Tx, dal.Tasks, key)
		if err != nil {
			return err
		}
		if jsonx.Str(c.Task, "space_id") != space || role == "worker" && jsonx.Str(c.Task, "worker_id") != jsonx.Str(c.Auth, "subject") {
			return model.Forbidden
		}
		if role == "worker" && policy.TaskTerminal(jsonx.Str(c.Task, "state")) && c.Route.Path != "spaces/:space/tasks/:task/reports" {
			return model.Forbidden
		}
	} else if jsonx.Str(c.Auth, "task_id") != "" && !policy.WorkerInboxOperation(c.Route.Path) {
		return model.Forbidden
	}
	if key := c.Params["worker"]; role == "worker" && key != "" && key != jsonx.Str(c.Auth, "subject") {
		return model.Forbidden
	}
	if role == "daemon" {
		return nil
	}
	commands := jsonx.List(c.Auth, "commands")
	if !slices.Contains(commands, any(c.Route.Path)) {
		return model.Forbidden
	}
	if role == "router" && c.Space["state"] == "unknown" && c.Route.Method != "GET" &&
		c.Route.Path != model.RouterInboxAckRoute && c.Route.Path != model.RouterReplyRoute && c.Route.Path != model.WorkerMessageRoute {
		return model.NotReady
	}
	return nil
}

// Operation runs after authorization and replay checks, in the request transaction.
type Operation func(request Request) (model.Object, error)

func (c *request) execute(apply Operation) (model.Object, error) {
	// Inbox ACKs are idempotent by event stream. Check item scope before
	// acknowledging every request, including retries with a different grant.
	if c.Body == nil || c.Route.Path == model.CooperativeMembershipRoute ||
		c.Route.Path == model.WorkerInboxAckRoute || c.Route.Path == model.RouterInboxAckRoute {
		return apply(c)
	}
	nameRequest := jsonx.Has(c.Body, "display_name") && (c.Route.Path == "spaces/:space/cooperative-registrations" || c.Route.Path == "spaces/:space/attachments")
	if nameRequest {
		name, ok := protocol.NormalizeDisplayName(c.Body["display_name"])
		if !ok {
			return nil, collab.InvalidDisplayName
		}
		c.Body["display_name"] = name
	}
	req := jsonx.Str(c.Body, "request_id")
	if c.Route.Path == "spawns/:spawn/consume" {
		sp, err := dal.CollabGet(c.Tx, dal.Spawns, c.Params["spawn"])
		if err != nil {
			return nil, err
		}
		if err := c.CheckSpawnTicket(sp); err != nil {
			return nil, err
		}
	}
	if c.Route.Path == "spaces" && jsonx.Str(c.Auth, "role") == "worker" && req != jsonx.Str(c.Auth, "create_request") {
		return nil, model.Forbidden
	}
	subject := []string{jsonx.Str(c.Auth, "role"), jsonx.Str(c.Auth, "subject"), jsonx.Str(c.Auth, "daemon_id")}
	if c.Auth["attach_mode"] == collab.Cooperative {
		subject = append(subject, fmt.Sprint(c.Auth["membership_epoch"]))
		if jsonx.Str(c.Auth, "task_id") != "" {
			subject = append(subject, jsonx.Str(c.Auth, "task_id"), jsonx.Str(c.Auth, "claim_id"))
		}
	}
	if c.Auth["attach_mode"] == "controlled" && jsonx.Num(c.Auth, "membership_epoch") > 1 {
		subject = append(subject, fmt.Sprint(c.Auth["membership_epoch"]))
	}
	if jsonx.Str(c.Auth, "role") == "daemon" {
		subject = append(subject, policy.CollabDigest([]byte(c.Secret)))
	}
	if c.Route.Path == "spawns/:spawn/consume" {
		subject = append(subject, jsonx.Str(c.Body, "daemon_instance_id"))
	}
	key := policy.CollabDigest(protocol.JSONBytes(subject))
	op := string(protocol.JSONBytes([]any{c.Route.Path, c.Params}))
	payload := any(c.Body)
	if len(c.MessageImages) != 0 {
		parts := []any{c.Body}
		for _, image := range c.MessageImages {
			parts = append(parts, image.Metadata)
		}
		payload = parts
	}
	sum := policy.CollabDigest(protocol.JSONBytes(payload))
	var old, raw string
	err := dal.ReplayRequest(c.Tx, key, op, req).Scan(&old, &raw)
	if err == nil {
		return c.replayResult(raw, old, sum, nameRequest)
	}
	if !dal.IsMissing(err) {
		return nil, err
	}
	out, err := apply(c)
	if err != nil {
		return nil, err
	}
	_, err = dal.SaveRequest(c.Tx, key, op, req, sum, c.Route.Status, protocol.JSONBytes(out))
	if err == nil && c.Route.Path == "tokens" {
		return c.DeliverToken(out)
	}
	return out, err
}

func (c *request) replayResult(raw, old, sum string, nameRequest bool) (model.Object, error) {
	out, err := dal.CollabObject([]byte(raw))
	if err != nil {
		return nil, err
	}
	if old != sum && nameRequest {
		// Match requests stored before the name was normalized for hashing.
		legacyName := jsonx.Str(out, "display_name")
		if legacyName != "" && textnorm.NFC(legacyName) == c.Body["display_name"] {
			normalized := c.Body["display_name"]
			c.Body["display_name"] = legacyName
			sum = policy.CollabDigest(protocol.JSONBytes(c.Body))
			c.Body["display_name"] = normalized
		}
	}
	if old != sum && c.Route.Path == "spaces" && jsonx.Has(out, "goal") &&
		jsonx.Has(c.Body, "name") && !jsonx.Has(c.Body, "goal") {
		// Compare with the original create body without changing validation for new requests.
		legacy := maps.Clone(c.Body)
		legacy["goal"] = legacy["name"]
		delete(legacy, "name")
		sum = policy.CollabDigest(protocol.JSONBytes(legacy))
	}
	if old != sum {
		if c.Auth["attach_mode"] == collab.Cooperative || c.Route.Path == "spaces/:space/cooperative-registrations" {
			return nil, model.RequestConflict
		}
		return nil, model.Conflict
	}
	if c.Route.Path == "spaces/:space/cooperative-registrations" {
		w, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(out, "worker_id"))
		if err != nil {
			return nil, err
		}
		if jsonx.Num(w, "membership_epoch") != jsonx.Num(out, "membership_epoch") || w["state"] != "attached" {
			return nil, model.Forbidden
		}
		return c.RegistrationView(w)
	}
	if c.Route.Path == "spaces/:space/workers/:worker/detach" && c.Auth["attach_mode"] == collab.Cooperative {
		w, err := c.Worker()
		if err != nil {
			return nil, err
		}
		return policy.PublicFields(w, "worker_id", "state", "membership_epoch"), nil
	}
	if c.Route.Path == "tokens" {
		return c.DeliverToken(out)
	}
	if c.Route.Path == "spawns/:spawn/consume" {
		sp, err := dal.CollabGet(c.Tx, dal.Spawns, c.Params["spawn"])
		if err != nil {
			return nil, err
		}
		return policy.SpawnGrant(sp, false), nil
	}
	if c.Route.Path == "approvals/:spawn" {
		sp, err := dal.CollabGet(c.Tx, dal.Spawns, c.Params["spawn"])
		if err != nil {
			return nil, err
		}
		space, err := dal.CollabGet(c.Tx, dal.Spaces, jsonx.Str(sp, "space_id"))
		if err != nil {
			return nil, err
		}
		if jsonx.Str(space, "owner_id") != jsonx.Str(c.Auth, "subject") {
			return nil, model.Forbidden
		}
		return c.PublicSpawn(sp), nil
	}
	if c.Route.Path == "claims" {
		if err := c.CheckTaskClaimStart(out); err != nil {
			return nil, err
		}
	}
	if c.Route.Path == "spaces" {
		legacy := jsonx.Has(out, "goal")
		dal.NormalizeSpaceRecord(out)
		// User responses already pass through the outgoing redaction path.
		if legacy && c.Auth["role"] == "worker" {
			name := model.Object{"name": out["name"]}
			if err := c.RedactUserText(context.Background(), name); err != nil {
				return nil, err
			}
			out["name"] = name["name"]
		}
	} else if c.Route.Path == model.RenameRouterRoute || c.Route.Path == "spaces/:space/finish" {
		dal.NormalizeSpaceRecord(out)
	}
	return out, nil
}
