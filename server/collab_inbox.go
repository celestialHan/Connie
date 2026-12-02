package server

import (
	"database/sql"
	"errors"
)

func workerInboxOperation(path string) bool {
	return path == workerInboxRoute || path == workerInboxItemRoute || path == workerInboxAckRoute
}

func bindWorkerInbox(data Object, worker string, epoch int64) {
	data["inbox_worker_id"], data["membership_epoch"] = worker, epoch
}

// Legacy cooperative entries and unversioned controlled entries remain readable.
const inboxRecipient = `COALESCE(json_extract(data,'$.inbox_worker_id'),
  json_extract(data,'$.cooperative_worker_id'),
  CASE WHEN kind='task' THEN json_extract(data,'$.task.worker_id')
       WHEN kind='reply' AND json_extract(data,'$.target_role')='worker' THEN json_extract(data,'$.worker_id') END)`

// Router mail is scoped to the space so it remains readable after a Router rebind.
const routerInboxEvent = `(kind IN ('question','result_available')
  OR (kind IN ('message','reply') AND json_extract(data,'$.target_role')='router'))`
const inboxEpoch = `COALESCE(json_extract(data,'$.membership_epoch'),1)`
const inboxRead = `EXISTS (SELECT 1 FROM collab_event ack WHERE ack.stream='cooperative-ack:'||e.stream
  AND ack.seq=1 AND ack.kind='read' AND ack.space_id=e.space_id
  AND json_extract(ack.data,'$.item_id')=json_extract(e.data,'$.work_id'))`
const cooperativeDeliveryData = `CASE WHEN e.kind IN ('message','reply') AND ` + inboxRecipient + ` IS NOT NULL
  AND ` + inboxRead + ` THEN json_set(e.data,'$.delivery_state','read') ELSE e.data END`
const inboxData = `CASE WHEN ` + inboxRead + ` THEN json_set(` + inboxTaskData + `,'$.read',json('true'))
  ELSE ` + inboxTaskData + ` END`
const inboxTaskData = `CASE WHEN e.kind='task' THEN COALESCE(
  (SELECT json_set(e.data,'$.task.state',t.data -> '$.state',
                         '$.task.queued',t.data -> '$.queued',
                         '$.task.cancel_requested',t.data -> '$.cancel_requested')
   FROM collab_task t WHERE t.id=json_extract(e.data,'$.task.task_id')), e.data)
  ELSE ` + cooperativeDeliveryData + ` END`

func (c *collabCall) inbox() (Object, error) {
	filter := ` FROM collab_event e WHERE e.space_id=? AND `
	args := []any{c.p["space"]}
	if c.auth["role"] == "router" {
		filter += routerInboxEvent
	} else {
		w, err := c.worker()
		if err != nil {
			return nil, err
		}
		if !enum("attached", "detaching")(w["state"]) {
			return nil, forbidden
		}
		task := str(c.auth, "task_id")
		filter += inboxRecipient + `=? AND ` + inboxEpoch + `=?
      AND (?='' OR COALESCE(json_extract(e.data,'$.task.task_id'),json_extract(e.data,'$.task_id'))=?)`
		args = append(args, w["worker_id"], controlledEpoch(w), task, task)
	}
	itemProjection := `SELECT json_object('cursor',e.cursor,'kind',e.kind,'data',json(` + inboxData + `))`
	if item := c.p["item"]; item != "" {
		filter += ` AND json_extract(e.data,'$.work_id')=?`
		args = append(args, item)
		if c.route.method == "GET" {
			var raw []byte
			err := c.tx.QueryRow(itemProjection+filter, args...).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, forbidden
			}
			if err != nil {
				return nil, err
			}
			return collabObject(raw)
		}
		if !shape(c.body, map[string]rule{"request_id": id}, nil) {
			return nil, invalid
		}
		var stream string
		err := c.tx.QueryRow(`SELECT e.stream`+filter, args...).Scan(&stream)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, forbidden
		}
		if err != nil {
			return nil, err
		}
		_, err = c.event("cooperative-ack:"+stream, "read", c.p["space"], 1, Object{"item_id": item})
		return Object{"state": "read", "item_id": item}, err
	}
	items, err := collabRows(c.tx, itemProjection+filter+` AND e.cursor>? ORDER BY e.cursor LIMIT 51`, append(args, c.after)...)
	if err != nil {
		return nil, err
	}
	page, cursor, budget := []Object{}, c.after, collabPageBytes-1024
	for _, item := range items {
		if len(page) == 50 {
			break
		}
		if len(jsonBytes(item))+1 > collabPageBytes-1024 {
			data := obj(item, "data")
			summary := publicFields(data, "work_id", "space_id", "inbox_worker_id", "membership_epoch", "delivery_state", "read")
			summary["detail_required"] = true
			item["data"] = summary
		}
		budget -= len(jsonBytes(item)) + 1
		if budget < 0 {
			break
		}
		page, cursor = append(page, item), num(item, "cursor")
	}
	return Object{"items": page, "cursor": cursor, "has_more": len(items) > len(page)}, nil
}

func (c *collabCall) sendWorkerMessage() (Object, error) {
	if !shape(c.body, map[string]rule{"request_id": id, "text": text}, nil) {
		return nil, invalid
	}
	worker, err := collabGet(c.tx, workers, c.p["worker"])
	if err != nil {
		return nil, err
	}
	if worker["space_id"] != c.p["space"] {
		return nil, forbidden
	}
	if worker["state"] != "attached" || !dispatchableSpace(c.space["state"]) {
		return nil, notReady
	}
	work, err := c.workerNotice("message", Object{"text": c.body["text"]}, worker)
	return publicFields(work, "work_id", "space_id", "worker_id", "kind", "created_at", "delivery_id", "delivery_state"), err
}

func (c *collabCall) workerNotice(kind string, data, worker Object) (Object, error) {
	bindWorkerInbox(data, str(worker, "worker_id"), controlledEpoch(worker))
	data["worker_id"], data["delivery_state"] = worker["worker_id"], "queued"
	if worker["attach_mode"] == cooperative {
		data["cooperative_worker_id"] = worker["worker_id"]
	} else {
		data["target_role"] = "worker"
	}
	return c.notice(kind, data)
}

func (c *collabCall) questionWorker(question Object) (Object, error) {
	if question["space_id"] != c.p["space"] {
		return nil, forbidden
	}
	worker, err := collabGet(c.tx, workers, str(question, "worker_id"))
	if err != nil && err != notFound {
		return nil, err
	}
	epoch := num(question, "question_epoch")
	if epoch == 0 {
		epoch = 1 // Controlled questions created before membership binding.
	}
	if worker["space_id"] != c.p["space"] || !enum("attached", "detaching")(worker["state"]) ||
		controlledEpoch(worker) != epoch {
		return nil, notReady
	}
	return worker, nil
}
