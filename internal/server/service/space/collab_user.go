package space

import (
	"database/sql"
	"errors"
	"strings"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *Request) AuthorizeUserSpace(space string) error {
	var err error
	if c.Route.Path == model.DeleteSpaceRoute {
		// The owner can retry a deletion after losing the response.
		c.Space, err = dal.CollabRecord(c.Tx, dal.Spaces, space)
	} else {
		c.Space, err = dal.CollabGet(c.Tx, dal.Spaces, space)
	}
	if err == model.NotFound && c.Route.Path != model.RenameSpaceRoute || err == nil && wirejson.Str(c.Space, "owner_id") != wirejson.Str(c.Auth, "subject") {
		return model.Forbidden
	}
	if err != nil {
		return err
	}
	if key := c.Params["task"]; key != "" {
		c.Task, err = dal.CollabGet(c.Tx, dal.Tasks, key)
		if err == nil && wirejson.Str(c.Task, "space_id") != space {
			return model.Forbidden
		}
	}
	return err
}

func (c *Request) UserSpaceOperation() (model.Object, error) {
	space := c.Params["space"]
	switch c.Route.Path {
	case "spaces":
		if c.Route.Method == "POST" {
			value, err := c.CreateSpace()
			if err != nil {
				return nil, err
			}
			return collab.PublicSpace(value), nil
		}
		items, err := dal.UserSpaces(c.Tx, c.Auth["subject"])
		for i, item := range items {
			items[i] = collab.PublicSpace(item)
		}
		return model.Object{"items": items}, err
	case model.EnableSpawnAutoApprovalRoute, model.DisableSpawnAutoApprovalRoute:
		if !wirejson.Shape(c.Body, map[string]wirejson.Rule{"request_id": wirejson.ID}, nil) {
			return nil, model.Invalid
		}
		enabled := c.Route.Path == model.EnableSpawnAutoApprovalRoute
		c.Space["auto_approve_spawn"] = enabled
		c.Space["spawn_verified"] = enabled && c.SpawnVerified
		if err := dal.CollabSave(c.Tx, dal.Spaces, space, c.Space); err != nil {
			return nil, err
		}
		return model.Object{"space_id": space, "auto_approve_spawn": enabled}, nil
	case model.DeleteSpaceRoute:
		return c.DeleteSpace()
	case model.RenameSpaceRoute:
		name, err := c.requestedProjectName(nil)
		if err != nil {
			return nil, err
		}
		c.Space["name"] = name
		if err := dal.CollabSave(c.Tx, dal.Spaces, space, c.Space); err != nil {
			return nil, err
		}
		return collab.PublicSpace(c.Space), nil
	case model.RenameRouterRoute:
		name, err := c.Dependencies.RequestedMemberName()
		if err != nil {
			return nil, err
		}
		c.Space["session_name"], c.Space["display_name"] = name, name
		if err := dal.CollabSave(c.Tx, dal.Spaces, space, c.Space); err != nil {
			return nil, err
		}
		return collab.PublicSpace(c.Space), nil
	case "spaces/:space", "spaces/:space/tasks":
		items, err := dal.CollabList(c.Tx, dal.Tasks, space)
		for i, item := range items {
			items[i] = collab.PublicTask(item)
		}
		if c.Route.Path == "spaces/:space" {
			activity := "offline"
			if collab.DispatchableSpace(c.Space["state"]) || c.Space["state"] == "unknown" {
				router, err := c.LatestRouterClaim(space)
				if err != nil {
					return nil, err
				}
				if wirejson.Str(router, "state") == "started" && wirejson.ID(router["session_id"]) {
					activity, _ = c.Activity(wirejson.Str(router, "daemon_id"))
				}
			}
			return model.Object{"space": collab.PublicSpace(c.Space), "tasks": items, "router_activity_state": activity}, nil
		}
		return model.Object{"items": items}, err
	case "spaces/:space/tasks/:task":
		key := c.Params["task"]
		artifacts, err := c.Dependencies.SpaceArtifacts(key)
		if err != nil {
			return nil, err
		}
		results, err := dal.FirstTaskResult(c.Tx, "task:"+key)
		out := model.Object{"task": collab.PublicTask(c.Task), "artifacts": artifacts, "result": nil}
		if len(results) > 0 {
			out["result"] = collab.PublicFields(results[0], "summary", "artifact_ids")
		}
		return out, err
	case "spaces/:space/workers":
		return c.Dependencies.UserWorkers(space)
	case "spaces/:space/artifacts":
		items, err := c.Dependencies.SpaceArtifacts("")
		return model.Object{"artifacts": items}, err
	case "spaces/:space/log":
		return c.UserLog()
	case model.WorkerMessageRoute:
		return c.SendWorkerMessage()
	case model.MessageRoute, "spaces/:space/inbox/:item/replies":
		return c.UserMessage()
	}
	return nil, model.NotFound
}

func (c *Request) DeleteSpace() (model.Object, error) {
	if !wirejson.Shape(c.Body, map[string]wirejson.Rule{"request_id": wirejson.ID}, nil) {
		return nil, model.Invalid
	}
	space := c.Params["space"]
	response := model.Object{"space_id": space, "deleted": true}
	if wirejson.Has(c.Space, "deleted_at") {
		return response, nil
	}
	active, err := c.Dependencies.InFlight("")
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
	c.Space["deleted_at"] = c.Now
	if err := c.SaveSpace("finished"); err != nil {
		return nil, err
	}
	if err := dal.DeleteIMBinding(c.Tx, space); err != nil {
		return nil, err
	}
	if _, err := dal.CompleteSpaceClaims(c.Tx, space); err != nil {
		return nil, err
	}
	if _, err := dal.DetachSpaceWorkers(c.Tx, space); err != nil {
		return nil, err
	}
	_, err = dal.RejectSpaceSpawns(c.Tx, space)
	return response, err
}

func (c *Request) UserLog() (model.Object, error) {
	// Project the first verified host launch for each spawn claim. Binding and
	// retries can follow it without adding a second announcement.
	items, err := dal.UserSpaceLog(c.Tx, c.Params["space"], c.After, c.LogPageLimit())
	for _, item := range items {
		data := wirejson.Obj(item, "data")
		// Claim and report evidence can contain arbitrary host fields.
		out := collab.PublicFields(data, "work_id", "item_id", "reply_id", "message_id", "space_id", "created_at",
			"text", "images", "question", "worker_id", "summary", "instruction", "reason", "task_id", "artifact_ids", "spawn_id", "delivery_id", "delivery_state", "delivery_reason",
			"outcome", "router_intro", "auto_approved", "sender_role", "mentions", "reply_to", "from")
		if quote := wirejson.Obj(data, "reply_to"); item["kind"] == "message" && quote != nil {
			out["reply_to"] = collab.PublicFields(quote, "cursor", "text")
		} else {
			delete(out, "reply_to")
		}
		if channel := wirejson.Str(wirejson.Obj(data, "origin"), "channel"); model.ValidIMProvider(channel) {
			out["origin_channel"] = channel
		}
		if task := wirejson.Obj(data, "task"); task != nil {
			out["task"] = collab.PublicTask(task)
		}
		if stream := wirejson.Str(item, "stream"); strings.HasPrefix(stream, "task:") {
			out["task_id"] = strings.TrimPrefix(stream, "task:")
		}
		if launch := wirejson.Obj(item, "worker_launch"); launch != nil {
			out["spawn_id"] = launch["spawn_id"]
			if wirejson.ID(launch["worker_id"]) {
				out["worker_id"] = launch["worker_id"]
			}
			if name := collab.CleanCollabName(wirejson.Str(launch, "session_name")); name != "" {
				out["session_name"] = name
			}
		}
		item["data"] = out
		delete(item, "stream")
		delete(item, "worker_launch")
	}
	return model.Object{"items": items}, err
}

func (c *Request) UserMessage() (model.Object, error) {
	space, item := c.Params["space"], c.Params["item"]
	required := map[string]wirejson.Rule{"request_id": wirejson.ID, "text": wirejson.Text}
	var optional map[string]wirejson.Rule
	if item == "" {
		optional = map[string]wirejson.Rule{"origin": model.ValidIMMessageOrigin, "mentions": validWorkerMentions(wirejson.Str(c.Body, "text")), "reply_to_cursor": replyCursor}
	}
	if item == "" && len(c.MessageImages) != 0 {
		delete(required, "text")
		optional["text"] = func(v any) bool {
			_, ok := v.(string)
			return ok
		}
	}
	if !wirejson.Shape(c.Body, required, optional) {
		return nil, model.Invalid
	}
	data := model.Object{"space_id": space, "text": wirejson.Str(c.Body, "text"), "created_at": c.Now}
	if item == "" {
		if origin := wirejson.Obj(c.Body, "origin"); origin != nil {
			if wirejson.Has(c.Body, "reply_to_cursor") {
				return nil, model.Invalid
			}
			data["origin"] = origin
		}
		if wirejson.Str(c.Space, "state") == "finished" {
			return nil, model.Conflict
		}
		if err := c.addConversationQuote(data, ""); err != nil {
			return nil, err
		}
		mentions, workers, err := c.messageMentions()
		if err != nil {
			return nil, err
		}
		if len(mentions) > 0 {
			data["mentions"] = mentions
		}
		if c.UserCreatedSpace() && wirejson.Enum("awaiting_attach", "ready")(c.Space["state"]) {
			if wirejson.Str(c.Space, "state") == "awaiting_attach" {
				if err := c.SaveSpace("ready"); err != nil {
					return nil, err
				}
			}
			if err := c.QueueIdleRouterWake(); err != nil {
				return nil, err
			}
		}
		key := collab.RandomCollabID()
		if len(c.MessageImages) != 0 {
			images, err := c.saveMessageImages(key)
			if err != nil {
				return nil, err
			}
			data["images"] = images
		}
		data["message_id"], data["kind"] = key, "message"
		c.PrepareDelivery(data, key, "router")
		if _, err := c.Dependencies.Event("message:"+key, "message", space, 1, data); err != nil {
			return nil, err
		}
		for _, worker := range workers {
			copy := model.Object{"mention_message_id": key, "text": data["text"], "sender_role": "user"}
			if _, err := c.WorkerNotice("message", copy, worker); err != nil {
				return nil, err
			}
		}
		return collab.PublicFields(data, "space_id", "text", "images", "created_at", "message_id", "reply_id", "item_id", "kind", "delivery_id", "delivery_state", "mentions", "reply_to"), nil
	}

	return c.replyToNotice(space, item, data)
}

func (c *Request) replyToNotice(space, item string, data model.Object) (model.Object, error) {
	var ownerSpace, kind, source string
	err := dal.NoticeSource(c.Tx, "notice:"+item).Scan(&ownerSpace, &kind, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.NotFound
	}
	if err != nil {
		return nil, err
	}
	if ownerSpace != space {
		return nil, model.Forbidden
	}
	if !wirejson.Enum("question", "decision")(kind) || wirejson.Str(c.Space, "state") == "finished" {
		return nil, model.Conflict
	}
	stream := "reply:" + item
	var replied bool
	if err := dal.HasEvent(c.Tx, stream).Scan(&replied); err != nil {
		return nil, err
	}
	if replied {
		return nil, model.Conflict
	}
	data["item_id"], data["reply_id"], data["kind"] = item, collab.RandomCollabID(), "reply"
	if kind == "question" {
		question, err := dal.CollabObject([]byte(source))
		if err != nil {
			return nil, err
		}
		worker, err := c.QuestionWorker(question)
		if err != nil {
			return nil, err
		}
		collab.BindWorkerInbox(data, wirejson.Str(worker, "worker_id"), collab.ControlledEpoch(worker))
		if worker["attach_mode"] == collab.Cooperative {
			data["work_id"], data["cooperative_worker_id"] = data["reply_id"], question["worker_id"]
			data["delivery_state"] = "queued"
			if len(wirejson.JSONBytes(data)) > collab.MaxCooperativeInboxItem {
				return nil, model.TooLarge
			}
		} else {
			c.PrepareDelivery(data, wirejson.Str(data, "reply_id"), "worker")
		}
		data["worker_id"] = question["worker_id"]
	} else {
		c.PrepareDelivery(data, wirejson.Str(data, "reply_id"), "router")
	}
	_, err = c.Dependencies.Event(stream, "reply", space, 1, data)
	return collab.PublicFields(data, "space_id", "text", "created_at", "message_id", "reply_id", "item_id", "kind", "delivery_id", "delivery_state"), err
}

// Offsets count Unicode code points in the submitted text, including the @.
func validWorkerMentions(text string) wirejson.Rule {
	return func(value any) bool {
		items, ok := value.([]any)
		if !ok || len(items) > 50 {
			return false
		}
		legacy := map[string]wirejson.Rule{"worker_id": wirejson.ID}
		if len(items) == 0 || wirejson.Shape(items[0], legacy, nil) {
			return wirejson.Array(func(item any) bool {
				return wirejson.Shape(item, legacy, nil)
			})(items)
		}
		runes := []rune(text)
		var previousEnd int64
		for _, item := range items {
			offset := wirejson.Integer(previousEnd, int64(len(runes)))
			if !wirejson.Shape(item, map[string]wirejson.Rule{
				"worker_id": wirejson.ID, "start": offset, "end": offset,
			}, map[string]wirejson.Rule{"label": wirejson.Text}) {
				return false
			}
			mention := item.(model.Object)
			start, end := wirejson.Num(mention, "start"), wirejson.Num(mention, "end")
			if end <= start+1 || runes[start] != '@' || strings.TrimSpace(string(runes[start+1:end])) == "" {
				return false
			}
			if wirejson.Has(mention, "label") && wirejson.Str(mention, "label") != string(runes[start:end]) {
				return false
			}
			previousEnd = end
		}
		return true
	}
}

func (c *Request) messageMentions() ([]model.Object, []model.Object, error) {
	var mentions, recipients []model.Object
	seen := map[string]bool{}
	for _, item := range wirejson.List(c.Body, "mentions") {
		mention := item.(model.Object)
		id := wirejson.Str(mention, "worker_id")
		if !seen[id] || wirejson.Has(mention, "start") {
			mentions = append(mentions, mention)
		}
		if seen[id] {
			continue
		}
		worker, err := dal.CollabGet(c.Tx, dal.Workers, id)
		if err == model.NotFound {
			return nil, nil, model.Invalid
		}
		if err != nil {
			return nil, nil, err
		}
		if worker["space_id"] != c.Params["space"] || id == wirejson.Str(c.Auth, "subject") {
			return nil, nil, model.Invalid
		}
		seen[id] = true
		if worker["state"] == "attached" {
			recipients = append(recipients, worker)
		}
	}
	return mentions, recipients, nil
}

func (c *Request) PrepareDelivery(data model.Object, key, target string) {
	data["work_id"], data["delivery_id"], data["daemon_id"] = key, key, c.Space["daemon_id"]
	data["target_role"], data["delivery_state"] = target, "queued"
}

func (c *Request) DeliveryReceipt() (model.Object, error) {
	b := c.Body
	if !wirejson.Shape(b, map[string]wirejson.Rule{"request_id": wirejson.ID, "work_id": wirejson.ID,
		"delivery_state": wirejson.Enum("delivered", "unsupported", "failed", "unknown")},
		map[string]wirejson.Rule{"delivery_reason": wirejson.Enum("host_unavailable", "host_rejected", "host_unconfirmed", "target_stopped"),
			"receipt_id": wirejson.ID, "session_id": wirejson.ID, "turn_id": wirejson.ID, "claim_id": wirejson.ID}) {
		return nil, model.Invalid
	}
	if b["delivery_state"] == "delivered" && (!wirejson.ID(b["receipt_id"]) || !wirejson.ID(b["session_id"])) ||
		b["delivery_state"] != "delivered" && !wirejson.Has(b, "delivery_reason") {
		return nil, model.Invalid
	}
	var raw string
	err := dal.DeliveryReceiptSource(c.Tx, b["work_id"], c.Auth["daemon_id"], c.Auth["owner_id"]).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.NotFound
	}
	if err != nil {
		return nil, err
	}
	work, err := dal.CollabObject([]byte(raw))
	if err != nil {
		return nil, err
	}
	space, err := dal.CollabGet(c.Tx, dal.Spaces, wirejson.Str(work, "space_id"))
	if err != nil {
		return nil, err
	}
	if !collab.Narrower(wirejson.Obj(space, "scope"), wirejson.Obj(c.Auth, "scope")) {
		return nil, model.Forbidden
	}
	if b["delivery_state"] == "delivered" {
		if err := c.VerifyDeliveryTarget(work, b); err != nil {
			return nil, err
		}
	}
	data := collab.PublicFields(b, "work_id", "delivery_state", "delivery_reason", "receipt_id", "session_id", "turn_id")
	if work["router_only"] == true {
		data["router_only"] = true
	}
	data["delivery_id"], data["space_id"], data["created_at"] = b["work_id"], work["space_id"], c.Now
	for _, key := range []string{"message_id", "reply_id", "item_id", "task_id"} {
		if wirejson.Has(work, key) {
			data[key] = work[key]
		}
	}
	_, err = c.Dependencies.Event("delivery:"+wirejson.Str(b, "work_id"), "delivery_receipt", wirejson.Str(work, "space_id"), 0, data)
	return model.Object{"work_id": b["work_id"]}, err
}

func (c *Request) RouterReply() (model.Object, error) {
	outcome := wirejson.Str(c.Body, "outcome")
	if !wirejson.Shape(c.Body, map[string]wirejson.Rule{"request_id": wirejson.ID, "text": wirejson.Text}, nil) &&
		!wirejson.Shape(c.Body, map[string]wirejson.Rule{"request_id": wirejson.ID, "outcome": wirejson.Enum("failed", "cancelled", "no_answer")}, nil) {
		return nil, model.Invalid
	}
	space, item := c.Params["space"], c.Params["item"]
	question, err := c.Dependencies.WorkItem(item)
	if err != nil && err != model.NotFound {
		return nil, err
	}
	if question["kind"] == "question" {
		if outcome != "" {
			return nil, model.Invalid
		}
		worker, err := c.QuestionWorker(question)
		if err != nil {
			return nil, err
		}
		out, err := c.WorkerNotice("reply", model.Object{"item_id": item, "text": c.Body["text"]}, worker)
		if err != nil {
			return nil, err
		}
		_, err = c.Dependencies.Event("cooperative-reply:"+item, "reply_binding", space, 1, model.Object{"work_id": out["work_id"]})
		return out, err
	}
	var owner string
	err = dal.MessageSpace(c.Tx, "message:"+item).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.NotFound
	}
	if err != nil {
		return nil, err
	}
	if owner != space {
		return nil, model.Forbidden
	}
	var replied bool
	if err := dal.HasFirstEvent(c.Tx, "router-reply:"+item).Scan(&replied); err != nil {
		return nil, err
	}
	if replied {
		return nil, model.EventConflict
	}
	if outcome != "" {
		data := model.Object{"space_id": space, "item_id": item, "outcome": outcome, "created_at": c.Now}
		_, err = c.Dependencies.Event("router-reply:"+item, "router_reply_closed", space, 1, data)
		return data, err
	}
	data := model.Object{"space_id": space, "item_id": item, "reply_id": collab.RandomCollabID(), "kind": "reply", "text": c.Body["text"], "created_at": c.Now}
	_, err = c.Dependencies.Event("router-reply:"+item, "reply", space, 1, data)
	return data, err
}

func (c *Request) VerifyDeliveryTarget(work, receipt model.Object) error {
	session := receipt["session_id"]
	switch {
	case work["kind"] == "steer":
		task, err := dal.CollabGet(c.Tx, dal.Tasks, wirejson.Str(work, "task_id"))
		if err != nil {
			return err
		}
		if session != task["session_id"] || !wirejson.ID(receipt["turn_id"]) || receipt["turn_id"] != task["turn_id"] {
			return model.Conflict
		}
	case work["target_role"] == "worker":
		worker, err := dal.CollabGet(c.Tx, dal.Workers, wirejson.Str(work, "worker_id"))
		if err != nil {
			return err
		}
		if session != worker["session_id"] || worker["space_id"] != work["space_id"] ||
			wirejson.Has(work, "membership_epoch") && collab.ControlledEpoch(worker) != collab.ControlledEpoch(work) {
			return model.Conflict
		}
	default:
		router, err := dal.CollabGet(c.Tx, dal.Claims, wirejson.Str(receipt, "claim_id"))
		if err != nil {
			return err
		}
		if router["kind"] != "wake" || !c.Dependencies.ControlsClaim(router) || session != router["session_id"] || router["space_id"] != work["space_id"] {
			return model.Conflict
		}
	}
	return nil
}
