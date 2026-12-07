package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"

	"connie/internal/pkg/textnorm"
	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *Request) AuthorizePath() error {
	role, space := wirejson.Str(c.Auth, "role"), c.Params["space"]
	if v := c.Params["daemon"]; v != "" && v != wirejson.Str(c.Auth, "daemon_id") {
		return model.Forbidden
	}
	if space == "" {
		if role == "worker" && c.Route.Path == "spaces" && wirejson.Str(c.Auth, "create_request") == "" {
			return model.Forbidden
		}
		return nil
	}
	if role == "user" {
		return c.AuthorizeUserSpace(space)
	}
	if role != "daemon" && space != wirejson.Str(c.Auth, "space_id") {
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
	if wirejson.Str(c.Space, "daemon_id") != wirejson.Str(c.Auth, "daemon_id") {
		return model.Forbidden
	}
	if role == "daemon" && (c.Space["owner_id"] != c.Auth["owner_id"] || !collab.Narrower(wirejson.Obj(c.Space, "scope"), wirejson.Obj(c.Auth, "scope"))) {
		return model.Forbidden
	}
	if key := c.Params["task"]; key != "" {
		if bound := wirejson.Str(c.Auth, "task_id"); bound != "" && bound != key {
			return model.Forbidden
		}
		c.Task, err = dal.CollabGet(c.Tx, dal.Tasks, key)
		if err != nil {
			return err
		}
		if wirejson.Str(c.Task, "space_id") != space || role == "worker" && wirejson.Str(c.Task, "worker_id") != wirejson.Str(c.Auth, "subject") {
			return model.Forbidden
		}
		if role == "worker" && collab.TaskTerminal(wirejson.Str(c.Task, "state")) && c.Route.Path != "spaces/:space/tasks/:task/reports" {
			return model.Forbidden
		}
	} else if wirejson.Str(c.Auth, "task_id") != "" && !collab.WorkerInboxOperation(c.Route.Path) {
		return model.Forbidden
	}
	if key := c.Params["worker"]; role == "worker" && key != "" && key != wirejson.Str(c.Auth, "subject") {
		return model.Forbidden
	}
	if role == "daemon" {
		return nil
	}
	commands := wirejson.List(c.Auth, "commands")
	if !slices.Contains(commands, any(c.Route.Path)) {
		return model.Forbidden
	}
	if role == "router" && c.Space["state"] == "unknown" && c.Route.Method != "GET" &&
		c.Route.Path != model.RouterInboxAckRoute && c.Route.Path != model.RouterReplyRoute && c.Route.Path != model.WorkerMessageRoute {
		return model.NotReady
	}
	return nil
}

func (c *Request) Execute() (model.Object, error) {
	// Inbox ACKs are idempotent by event stream. Check item scope before
	// acknowledging every request, including retries with a different grant.
	if c.Body == nil || c.Route.Path == model.CooperativeMembershipRoute ||
		c.Route.Path == model.WorkerInboxAckRoute || c.Route.Path == model.RouterInboxAckRoute {
		return c.Apply()
	}
	nameRequest := wirejson.Has(c.Body, "display_name") && (c.Route.Path == "spaces/:space/cooperative-registrations" || c.Route.Path == "spaces/:space/attachments")
	if nameRequest {
		name, ok := textnorm.NormalizeDisplayName(c.Body["display_name"])
		if !ok {
			return nil, collab.InvalidDisplayName
		}
		c.Body["display_name"] = name
	}
	req := wirejson.Str(c.Body, "request_id")
	if c.Route.Path == "spawns/:spawn/consume" {
		sp, err := dal.CollabGet(c.Tx, dal.Spawns, c.Params["spawn"])
		if err != nil {
			return nil, err
		}
		if err := c.CheckSpawnTicket(sp); err != nil {
			return nil, err
		}
	}
	if c.Route.Path == "spaces" && wirejson.Str(c.Auth, "role") == "worker" && req != wirejson.Str(c.Auth, "create_request") {
		return nil, model.Forbidden
	}
	subject := []string{wirejson.Str(c.Auth, "role"), wirejson.Str(c.Auth, "subject"), wirejson.Str(c.Auth, "daemon_id")}
	if c.Auth["attach_mode"] == collab.Cooperative {
		subject = append(subject, fmt.Sprint(c.Auth["membership_epoch"]))
		if wirejson.Str(c.Auth, "task_id") != "" {
			subject = append(subject, wirejson.Str(c.Auth, "task_id"), wirejson.Str(c.Auth, "claim_id"))
		}
	}
	if c.Auth["attach_mode"] == "controlled" && wirejson.Num(c.Auth, "membership_epoch") > 1 {
		subject = append(subject, fmt.Sprint(c.Auth["membership_epoch"]))
	}
	if wirejson.Str(c.Auth, "role") == "daemon" {
		subject = append(subject, collab.CollabDigest([]byte(c.Secret)))
	}
	if c.Route.Path == "spawns/:spawn/consume" {
		subject = append(subject, wirejson.Str(c.Body, "daemon_instance_id"))
	}
	key := collab.CollabDigest(wirejson.JSONBytes(subject))
	op := string(wirejson.JSONBytes([]any{c.Route.Path, c.Params}))
	payload := any(c.Body)
	if len(c.MessageImages) != 0 {
		parts := []any{c.Body}
		for _, image := range c.MessageImages {
			parts = append(parts, image.Metadata)
		}
		payload = parts
	}
	sum := collab.CollabDigest(wirejson.JSONBytes(payload))
	var old, raw string
	err := dal.ReplayRequest(c.Tx, key, op, req).Scan(&old, &raw)
	if err == nil {
		out, err := dal.CollabObject([]byte(raw))
		if err != nil {
			return nil, err
		}
		if old != sum && nameRequest {
			// Match requests stored before the name was normalized for hashing.
			legacyName := wirejson.Str(out, "display_name")
			if legacyName != "" && textnorm.NFC(legacyName) == c.Body["display_name"] {
				normalized := c.Body["display_name"]
				c.Body["display_name"] = legacyName
				sum = collab.CollabDigest(wirejson.JSONBytes(c.Body))
				c.Body["display_name"] = normalized
			}
		}
		if old != sum && c.Route.Path == "spaces" && wirejson.Has(out, "goal") &&
			wirejson.Has(c.Body, "name") && !wirejson.Has(c.Body, "goal") {
			// Compare with the original create body without changing validation for new requests.
			legacy := maps.Clone(c.Body)
			legacy["goal"] = legacy["name"]
			delete(legacy, "name")
			sum = collab.CollabDigest(wirejson.JSONBytes(legacy))
		}
		if old != sum {
			if c.Auth["attach_mode"] == collab.Cooperative || c.Route.Path == "spaces/:space/cooperative-registrations" {
				return nil, model.RequestConflict
			}
			return nil, model.Conflict
		}
		if c.Route.Path == "spaces/:space/cooperative-registrations" {
			w, err := dal.CollabGet(c.Tx, dal.Workers, wirejson.Str(out, "worker_id"))
			if err != nil {
				return nil, err
			}
			if wirejson.Num(w, "membership_epoch") != wirejson.Num(out, "membership_epoch") || w["state"] != "attached" {
				return nil, model.Forbidden
			}
			return c.RegistrationView(w)
		}
		if c.Route.Path == "spaces/:space/workers/:worker/detach" && c.Auth["attach_mode"] == collab.Cooperative {
			w, err := c.Worker()
			if err != nil {
				return nil, err
			}
			return collab.PublicFields(w, "worker_id", "state", "membership_epoch"), nil
		}
		if c.Route.Path == "daemons/:daemon/capabilities" {
			if !c.WakeupEnabled {
				out["ws_wakeup"], out["http_fallback"] = false, true
			} else if out["ws_wakeup"] == true {
				// Replay can reestablish the declaration after a Server restart.
				enabled := true
				c.WakeupDeclaration = &enabled
			}
		}
		if c.Route.Path == "tokens" {
			return c.DeliverToken(out)
		}
		if c.Route.Path == "spawns/:spawn/consume" {
			sp, err := dal.CollabGet(c.Tx, dal.Spawns, c.Params["spawn"])
			if err != nil {
				return nil, err
			}
			return collab.SpawnGrant(sp, false), nil
		}
		if c.Route.Path == "approvals/:spawn" {
			sp, err := dal.CollabGet(c.Tx, dal.Spawns, c.Params["spawn"])
			if err != nil {
				return nil, err
			}
			space, err := dal.CollabGet(c.Tx, dal.Spaces, wirejson.Str(sp, "space_id"))
			if err != nil {
				return nil, err
			}
			if wirejson.Str(space, "owner_id") != wirejson.Str(c.Auth, "subject") {
				return nil, model.Forbidden
			}
			return c.PublicSpawn(sp), nil
		}
		if c.Route.Path == "claims" {
			if err := c.CheckTaskClaimStart(out); err != nil {
				return nil, err
			}
		}
		switch c.Route.Path {
		case "spaces":
			legacy := wirejson.Has(out, "goal")
			dal.NormalizeSpaceRecord(out)
			// User responses already pass through the outgoing redaction path.
			if legacy && c.Auth["role"] == "worker" {
				name := model.Object{"name": out["name"]}
				if err := c.RedactUserText(context.Background(), name, c.Tx.QueryContext); err != nil {
					return nil, err
				}
				out["name"] = name["name"]
			}
		case model.RenameRouterRoute, "spaces/:space/finish":
			dal.NormalizeSpaceRecord(out)
		}
		return out, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	out, err := c.Apply()
	if err != nil {
		return nil, err
	}
	_, err = dal.SaveRequest(c.Tx, key, op, req, sum, c.Route.Status, wirejson.JSONBytes(out))
	if err == nil && c.Route.Path == "tokens" {
		return c.DeliverToken(out)
	}
	return out, err
}

func (c *Request) Initiator() bool {
	return wirejson.Str(c.Space, "initiator") == collab.CollabWorkerSubject(wirejson.Str(c.Auth, "daemon_id"), wirejson.Str(c.Auth, "owner_id"), wirejson.Str(c.Auth, "session_id"), "")
}

func (c *Request) Apply() (model.Object, error) {
	switch c.Route.Path {
	case model.MessageImageRoute:
		return nil, c.ReadMessageImage()
	case "tokens":
		return c.Issue()
	case "wake":
		return model.Object{"code": model.NotReady.Code, "message": model.NotReady.Message, "ws_wakeup": false, "http_fallback": true}, nil
	case "approvals", "approvals/:spawn", "spawns/:spawn/consume", "spaces/:space/spawns", "spaces/:space/spawns/:spawn":
		return c.Spawn()
	case "daemons/:daemon/capabilities", "daemons/:daemon/work", "daemons/:daemon/receipts", "claims", "claims/:claim/events":
		return c.Control()
	}
	if wirejson.Str(c.Auth, "role") == "user" {
		switch c.Route.Path {
		case model.RenameWorkerRoute, model.DeleteWorkerRoute:
			return c.UserWorkerOperation()
		case model.SpaceIMRoute:
			return c.IMProjects.Settings(c.Tx, c.CollabInput)
		}
		return c.UserSpaceOperation()
	}
	if c.Route.Path == "spaces" {
		return c.CreateSpace()
	}
	return c.SpaceOperation()
}
