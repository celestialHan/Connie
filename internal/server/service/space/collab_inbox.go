package space

import (
	"database/sql"
	"errors"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *Request) Inbox() (model.Object, error) {
	inbox := dal.Inbox{Space: c.Params["space"], Router: c.Auth["role"] == "router"}
	if !inbox.Router {
		w, err := c.Dependencies.Worker()
		if err != nil {
			return nil, err
		}
		if !wirejson.Enum("attached", "detaching")(w["state"]) {
			return nil, model.Forbidden
		}
		inbox.Worker, inbox.Epoch = w["worker_id"], collab.ControlledEpoch(w)
		inbox.Task = wirejson.Str(c.Auth, "task_id")
	}
	if item := c.Params["item"]; item != "" {
		if c.Route.Method == "GET" {
			var raw []byte
			err := dal.FindInboxItem(c.Tx, inbox, item).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, model.Forbidden
			}
			if err != nil {
				return nil, err
			}
			return dal.CollabObject(raw)
		}
		if !wirejson.Shape(c.Body, map[string]wirejson.Rule{"request_id": wirejson.ID}, nil) {
			return nil, model.Invalid
		}
		var stream string
		var routerOnly bool
		err := dal.FindInboxStream(c.Tx, inbox, item).Scan(&stream, &routerOnly)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, model.Forbidden
		}
		if err != nil {
			return nil, err
		}
		data := model.Object{"item_id": item}
		if routerOnly {
			data["router_only"] = true
		}
		_, err = c.Dependencies.Event("cooperative-ack:"+stream, "read", c.Params["space"], 1, data)
		return model.Object{"state": "read", "item_id": item}, err
	}
	items, err := dal.InboxPage(c.Tx, inbox, c.After)
	if err != nil {
		return nil, err
	}
	page, cursor, budget := []model.Object{}, c.After, collab.CollabPageBytes-1024
	for _, item := range items {
		if len(page) == 50 {
			break
		}
		if len(wirejson.JSONBytes(item))+1 > collab.CollabPageBytes-1024 {
			data := wirejson.Obj(item, "data")
			summary := collab.PublicFields(data, "work_id", "space_id", "inbox_worker_id", "membership_epoch", "delivery_state", "read", "sender_role", "from", "item_id", "worker_id")
			summary["detail_required"] = true
			item["data"] = summary
		}
		budget -= len(wirejson.JSONBytes(item)) + 1
		if budget < 0 {
			break
		}
		page, cursor = append(page, item), wirejson.Num(item, "cursor")
	}
	return model.Object{"items": page, "cursor": cursor, "has_more": len(items) > len(page)}, nil
}

func (c *Request) SendRouterMessage() (model.Object, error) {
	if !wirejson.Shape(c.Body, messageRequired, map[string]wirejson.Rule{"item_id": wirejson.ID}) {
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
		"membership_epoch": collab.ControlledEpoch(worker), "target_role": "router", "delivery_state": "queued"}
	if err := c.messageReference(data, worker); err != nil {
		return nil, err
	}
	if len(wirejson.JSONBytes(data)) > collab.MaxCooperativeInboxItem-4096 {
		return nil, model.TooLarge
	}
	if err := c.QueueIdleRouterWake(); err != nil {
		return nil, err
	}
	work, err := c.Notice("message", data)
	return collab.PublicFields(work, messageFields...), err
}

var messageRequired = map[string]wirejson.Rule{"request_id": wirejson.ID, "text": wirejson.Text}

var messageFields = []string{"work_id", "space_id", "worker_id", "kind", "created_at", "delivery_id", "delivery_state", "sender_role", "from", "item_id"}

func (c *Request) messageReference(data, worker model.Object) error {
	item := wirejson.Str(c.Body, "item_id")
	if item == "" {
		return nil
	}
	var found int
	err := dal.FindConversationReference(c.Tx, c.Params["space"], wirejson.Str(worker, "worker_id"), collab.ControlledEpoch(worker), item).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Forbidden
	}
	if err == nil {
		data["item_id"] = item
	}
	return err
}

func (c *Request) SendWorkerMessage() (model.Object, error) {
	role := wirejson.Str(c.Auth, "role")
	var optional map[string]wirejson.Rule
	if role == "user" {
		optional = map[string]wirejson.Rule{"reply_to_cursor": replyCursor}
	}
	if role == "router" {
		optional = map[string]wirejson.Rule{"item_id": wirejson.ID, "from": wirejson.ID}
	}
	if !wirejson.Shape(c.Body, messageRequired, optional) {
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
	if worker["state"] != "attached" || state != "unknown" && !collab.DispatchableSpace(state) {
		return nil, model.NotReady
	}
	data := model.Object{"text": c.Body["text"], "sender_role": role}
	if role == "router" {
		subject := wirejson.Str(c.Auth, "subject")
		if wirejson.Has(c.Body, "from") && c.Body["from"] != subject {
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
	if role == "user" && len(wirejson.JSONBytes(data)) > collab.MaxCooperativeInboxItem-4096 {
		// Reserve space for both inbox envelopes, including their scoped IDs.
		return nil, model.TooLarge
	}
	work, err := c.WorkerNotice("message", data, worker)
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
		if quote := wirejson.Obj(data, "reply_to"); quote != nil {
			notice["reply_to"] = quote
		}
		_, err = c.Notice("worker_message_notice", notice)
		if err != nil {
			return nil, err
		}
		fields = append(fields, "text", "sender_role", "reply_to")
	}
	return collab.PublicFields(work, fields...), nil
}

func (c *Request) WorkerNotice(kind string, data, worker model.Object) (model.Object, error) {
	collab.BindWorkerInbox(data, wirejson.Str(worker, "worker_id"), collab.ControlledEpoch(worker))
	data["worker_id"], data["delivery_state"] = worker["worker_id"], "queued"
	if worker["attach_mode"] == collab.Cooperative {
		data["cooperative_worker_id"] = worker["worker_id"]
	} else {
		data["target_role"] = "worker"
	}
	return c.Notice(kind, data)
}

func (c *Request) QuestionWorker(question model.Object) (model.Object, error) {
	if question["space_id"] != c.Params["space"] {
		return nil, model.Forbidden
	}
	worker, err := dal.CollabGet(c.Tx, dal.Workers, wirejson.Str(question, "worker_id"))
	if err != nil && err != model.NotFound {
		return nil, err
	}
	epoch := wirejson.Num(question, "question_epoch")
	if epoch == 0 {
		epoch = 1 // Controlled questions created before membership binding.
	}
	if worker["space_id"] != c.Params["space"] || !wirejson.Enum("attached", "detaching")(worker["state"]) ||
		collab.ControlledEpoch(worker) != epoch {
		return nil, model.NotReady
	}
	return worker, nil
}

func (c *Request) NoticeWorkerCommandApproval() (model.Object, error) {
	b := c.Body
	if !wirejson.Shape(b, map[string]wirejson.Rule{
		"request_id": wirejson.ID, "approval_id": wirejson.ID, "worker_id": wirejson.ID,
		"task_id": wirejson.ID, "claim_id": wirejson.ID, "session_id": wirejson.ID,
	}, map[string]wirejson.Rule{"membership_epoch": wirejson.Integer(1, 1<<62)}) || b["approval_id"] != b["request_id"] {
		return nil, model.Invalid
	}
	task, err := dal.CollabGet(c.Tx, dal.Tasks, wirejson.Str(b, "task_id"))
	if err != nil {
		return nil, err
	}
	if task["space_id"] != c.Space["space_id"] || task["worker_id"] != b["worker_id"] ||
		task["claim_id"] != b["claim_id"] || task["session_id"] != b["session_id"] ||
		task["execution_mode"] == collab.Cooperative {
		return nil, model.Forbidden
	}
	if collab.TaskTerminal(wirejson.Str(task, "state")) || task["cancel_requested"] == true {
		return nil, model.NotReady
	}
	claim, err := dal.CollabGet(c.Tx, dal.Claims, wirejson.Str(b, "claim_id"))
	if err != nil {
		return nil, err
	}
	if claim["task_id"] != b["task_id"] || claim["space_id"] != task["space_id"] || !c.Dependencies.ControlsClaim(claim) {
		return nil, model.Forbidden
	}
	if !wirejson.Enum("claimed", "started")(claim["state"]) {
		return nil, model.NotReady
	}
	// When using a session grant, revalidate the task and membership without
	// delivering a new review request to the Router.
	if wirejson.Has(b, "membership_epoch") {
		worker, err := dal.CollabGet(c.Tx, dal.Workers, wirejson.Str(b, "worker_id"))
		if err != nil {
			return nil, err
		}
		epoch := wirejson.Num(b, "membership_epoch")
		if worker["state"] != "attached" || worker["space_id"] != task["space_id"] ||
			collab.ControlledEpoch(worker) != epoch || collab.ControlledEpoch(task) != epoch {
			return nil, model.NotReady
		}
		return model.Object{"approval_id": b["approval_id"]}, nil
	}
	return c.Notice("message", model.Object{
		"approval_id": b["approval_id"], "worker_id": b["worker_id"], "task_id": b["task_id"],
		"target_role": "router", "router_only": true, "notification_only": true, "delivery_state": "queued",
	})
}
