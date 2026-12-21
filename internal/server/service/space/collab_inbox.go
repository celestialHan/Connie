package space

import (
	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *request) authorizedInbox() (dal.Inbox, error) {
	inbox := dal.Inbox{Space: c.Params["space"], Router: c.Auth["role"] == "router"}
	if !inbox.Router {
		w, err := c.Dependencies.Worker()
		if err != nil {
			return dal.Inbox{}, err
		}
		if !jsonx.Enum("attached", "detaching")(w["state"]) {
			return dal.Inbox{}, model.Forbidden
		}
		inbox.Cooperative = w["attach_mode"] == collab.Cooperative
		inbox.Worker, inbox.Epoch = w["worker_id"], policy.ControlledEpoch(w)
		inbox.Task = jsonx.Str(c.Auth, "task_id")
	}
	return inbox, nil
}

func (c *request) ListInbox() (model.Object, error) {
	inbox, err := c.authorizedInbox()
	if err != nil {
		return nil, err
	}
	if c.InboxView == "summary" {
		return dal.InboxSummary(c.Tx, inbox, c.Params["item"])
	}
	var items []model.Object
	if c.InboxView == "unread" {
		items, err = dal.UnreadInboxPage(c.Tx, inbox)
	} else {
		items, err = dal.InboxPage(c.Tx, inbox, c.After)
	}
	if err != nil {
		return nil, err
	}
	page, cursor, budget := []model.Object{}, c.After, collab.CollabPageBytes-1024
	for _, item := range items {
		if len(page) == 50 {
			break
		}
		if len(protocol.JSONBytes(item))+1 > collab.CollabPageBytes-1024 {
			data := jsonx.Obj(item, "data")
			summary := policy.PublicFields(data, "work_id", "space_id", "inbox_worker_id", "membership_epoch", "delivery_state", "read", "sender_role", "from", "item_id", "worker_id")
			summary["detail_required"] = true
			item["data"] = summary
		}
		budget -= len(protocol.JSONBytes(item)) + 1
		if budget < 0 {
			break
		}
		page, cursor = append(page, item), jsonx.Num(item, "cursor")
	}
	return model.Object{"items": page, "cursor": cursor, "has_more": len(items) > len(page)}, nil
}

func (c *request) GetInboxItem() (model.Object, error) {
	inbox, err := c.authorizedInbox()
	if err != nil {
		return nil, err
	}
	if c.InboxView == "summary" {
		return dal.InboxSummary(c.Tx, inbox, c.Params["item"])
	}
	item := c.Params["item"]
	var raw []byte
	err = dal.FindInboxItem(c.Tx, inbox, item).Scan(&raw)
	if dal.IsMissing(err) {
		return nil, model.Forbidden
	}
	if err != nil {
		return nil, err
	}
	return dal.CollabObject(raw)
}

func (c *request) AcknowledgeInbox() (model.Object, error) {
	inbox, err := c.authorizedInbox()
	if err != nil {
		return nil, err
	}
	item := c.Params["item"]
	if !jsonx.Shape(c.Body, map[string]jsonx.Rule{"request_id": protocol.ValidID}, map[string]jsonx.Rule{"additional_items": jsonx.Array(protocol.ValidID)}) {
		return nil, model.Invalid
	}
	more := jsonx.List(c.Body, "additional_items")
	if len(more) >= 50 {
		return nil, model.Invalid
	}
	// One transaction per printed page. Validate each ID against the
	// caller's membership and task scope, including on sparse pages.
	if err := c.confirmItem(inbox, item); err != nil {
		return nil, err
	}
	for _, id := range more {
		if err := c.confirmItem(inbox, id.(string)); err != nil {
			return nil, err
		}
	}
	return model.Object{"state": "read", "item_id": item}, dal.AdvanceInbox(c.Tx, inbox)
}

func (c *request) confirmItem(inbox dal.Inbox, item string) error {
	var stream string
	var routerOnly bool
	err := dal.FindInboxStream(c.Tx, inbox, item).Scan(&stream, &routerOnly)
	if dal.IsMissing(err) {
		return model.Forbidden
	}
	if err != nil {
		return err
	}
	data := model.Object{"item_id": item}
	if routerOnly {
		data["router_only"] = true
	}
	_, err = c.Dependencies.Event("cooperative-ack:"+stream, "read", inbox.Space, 1, data)
	return err
}

func (c *request) SendRouterMessage() (model.Object, error) {
	if !jsonx.Shape(c.Body, messageRequired, map[string]jsonx.Rule{"item_id": protocol.ValidID}) {
		return nil, model.Invalid
	}
	if c.Space["state"] == "finished" {
		return nil, model.Conflict
	}
	worker, err := c.Dependencies.Worker()
	if err != nil {
		return nil, err
	}
	if worker["state"] != "attached" && !(worker["attach_mode"] == collab.Cooperative && worker["state"] == "detaching") {
		return nil, model.NotReady
	}
	data := model.Object{"text": c.Body["text"], "sender_role": "worker", "worker_id": worker["worker_id"],
		"membership_epoch": policy.ControlledEpoch(worker), "target_role": "router", "delivery_state": "queued"}
	if err := c.messageReference(data, worker); err != nil {
		return nil, err
	}
	if len(protocol.JSONBytes(data)) > collab.MaxCooperativeInboxItem-4096 {
		return nil, model.TooLarge
	}
	if err := c.QueueIdleRouterWake(); err != nil {
		return nil, err
	}
	work, err := c.Notice("message", data)
	return policy.PublicFields(work, messageFields...), err
}

var messageRequired = map[string]jsonx.Rule{"request_id": protocol.ValidID, "text": jsonx.Text}

var messageFields = []string{"work_id", "space_id", "worker_id", "kind", "created_at", "delivery_id", "delivery_state", "sender_role", "from", "item_id"}

func (c *request) messageReference(data, worker model.Object) error {
	item := jsonx.Str(c.Body, "item_id")
	if item == "" {
		return nil
	}
	var found int
	err := dal.FindConversationReference(c.Tx, c.Params["space"], jsonx.Str(worker, "worker_id"), policy.ControlledEpoch(worker), item).Scan(&found)
	if dal.IsMissing(err) {
		return model.Forbidden
	}
	if err == nil {
		data["item_id"] = item
	}
	return err
}

func (c *request) SendWorkerMessage() (model.Object, error) {
	role := jsonx.Str(c.Auth, "role")
	var optional map[string]jsonx.Rule
	if role == "user" {
		optional = map[string]jsonx.Rule{"reply_to_cursor": replyCursor}
	}
	if role == "router" {
		optional = map[string]jsonx.Rule{"item_id": protocol.ValidID, "from": protocol.ValidID}
	}
	if !jsonx.Shape(c.Body, messageRequired, optional) {
		return nil, model.Invalid
	}
	worker, err := dal.CollabGet(c.Tx, dal.Workers, c.Params["worker"])
	if err == model.NotFound && c.Auth["role"] == "user" {
		return nil, model.Forbidden
	}
	if err != nil {
		return nil, err
	}
	if worker["space_id"] != c.Params["space"] {
		return nil, model.Forbidden
	}
	state := c.Space["state"]
	if worker["state"] != "attached" || state != "unknown" && !policy.DispatchableSpace(state) {
		return nil, model.NotReady
	}
	data := model.Object{"text": c.Body["text"], "sender_role": role}
	if role == "router" {
		subject := jsonx.Str(c.Auth, "subject")
		if jsonx.Has(c.Body, "from") && c.Body["from"] != subject {
			return nil, model.Forbidden
		}
		data["from"] = subject
		if err := c.messageReference(data, worker); err != nil {
			return nil, err
		}
	}
	if err := c.addConversationQuote(data, c.Params["worker"]); err != nil {
		return nil, err
	}
	if role == "user" && len(protocol.JSONBytes(data)) > collab.MaxCooperativeInboxItem-4096 {
		// Reserve space for both inbox envelopes, including their scoped IDs.
		return nil, model.TooLarge
	}
	work, err := c.workerNotice("message", data, worker)
	if err != nil {
		return nil, err
	}
	fields := messageFields
	if role == "user" {
		notice := model.Object{
			"target_role": "router", "router_only": true, "notification_only": true,
			"delivery_state": "queued", "worker_id": worker["worker_id"],
			"sender_role": role, "sender_id": c.Auth["subject"], "source_work_id": work["work_id"],
			"text": c.Body["text"],
		}
		if quote := jsonx.Obj(data, "reply_to"); quote != nil {
			notice["reply_to"] = quote
		}
		_, err = c.Notice("worker_message_notice", notice)
		if err != nil {
			return nil, err
		}
		fields = append(fields, "text", "sender_role", "reply_to")
	}
	return policy.PublicFields(work, fields...), nil
}

func (c *request) workerNotice(kind string, data, worker model.Object) (model.Object, error) {
	policy.BindWorkerInbox(data, jsonx.Str(worker, "worker_id"), policy.ControlledEpoch(worker))
	data["worker_id"], data["delivery_state"] = worker["worker_id"], "queued"
	if worker["attach_mode"] == collab.Cooperative {
		data["cooperative_worker_id"] = worker["worker_id"]
	} else {
		data["target_role"] = "worker"
	}
	return c.Notice(kind, data)
}

func (c *request) questionWorker(question model.Object) (model.Object, error) {
	if question["space_id"] != c.Params["space"] {
		return nil, model.Forbidden
	}
	worker, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(question, "worker_id"))
	if err != nil && err != model.NotFound {
		return nil, err
	}
	epoch := jsonx.Num(question, "question_epoch")
	if epoch == 0 {
		epoch = 1 // Controlled questions created before membership binding.
	}
	if worker["space_id"] != c.Params["space"] || !jsonx.Enum("attached", "detaching")(worker["state"]) ||
		policy.ControlledEpoch(worker) != epoch {
		return nil, model.NotReady
	}
	return worker, nil
}

func (c *request) NoticeWorkerCommandApproval() (model.Object, error) {
	b := c.Body
	if !jsonx.Shape(b, map[string]jsonx.Rule{
		"request_id": protocol.ValidID, "approval_id": protocol.ValidID, "worker_id": protocol.ValidID,
		"task_id": protocol.ValidID, "claim_id": protocol.ValidID, "session_id": protocol.ValidID,
	}, map[string]jsonx.Rule{"membership_epoch": jsonx.Integer(1, 1<<62)}) || b["approval_id"] != b["request_id"] {
		return nil, model.Invalid
	}
	task, err := dal.CollabGet(c.Tx, dal.Tasks, jsonx.Str(b, "task_id"))
	if err != nil {
		return nil, err
	}
	if task["space_id"] != c.Space["space_id"] || task["worker_id"] != b["worker_id"] ||
		task["claim_id"] != b["claim_id"] || task["session_id"] != b["session_id"] ||
		task["execution_mode"] == collab.Cooperative {
		return nil, model.Forbidden
	}
	if policy.TaskTerminal(jsonx.Str(task, "state")) || task["cancel_requested"] == true {
		return nil, model.NotReady
	}
	claim, err := dal.CollabGet(c.Tx, dal.Claims, jsonx.Str(b, "claim_id"))
	if err != nil {
		return nil, err
	}
	if claim["task_id"] != b["task_id"] || claim["space_id"] != task["space_id"] || !c.Dependencies.ControlsClaim(claim) {
		return nil, model.Forbidden
	}
	if !jsonx.Enum("claimed", "started")(claim["state"]) {
		return nil, model.NotReady
	}
	// When using a session grant, revalidate the task and membership without
	// delivering a new review request to the Router.
	if jsonx.Has(b, "membership_epoch") {
		worker, err := dal.CollabGet(c.Tx, dal.Workers, jsonx.Str(b, "worker_id"))
		if err != nil {
			return nil, err
		}
		epoch := jsonx.Num(b, "membership_epoch")
		if worker["state"] != "attached" || worker["space_id"] != task["space_id"] ||
			policy.ControlledEpoch(worker) != epoch || policy.ControlledEpoch(task) != epoch {
			return nil, model.NotReady
		}
		return model.Object{"approval_id": b["approval_id"]}, nil
	}
	return c.Notice("message", model.Object{
		"approval_id": b["approval_id"], "worker_id": b["worker_id"], "task_id": b["task_id"],
		"target_role": "router", "router_only": true, "notification_only": true, "delivery_state": "queued",
	})
}
