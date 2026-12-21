package space

import (
	"strings"

	"connie/internal/infra/jsonx"
	"connie/internal/server/dal"
	"connie/internal/server/model"
)

var replyCursor = jsonx.Integer(1, 1<<53-1)

func (c *request) addConversationQuote(message model.Object, worker string) error {
	if !jsonx.Has(c.Body, "reply_to_cursor") {
		return nil
	}
	cursor := jsonx.Num(c.Body, "reply_to_cursor")
	space := c.Params["space"]
	var kind, stream string
	var raw []byte
	err := dal.ConversationQuoteSource(c.Tx, space, cursor).Scan(&kind, &stream, &raw)
	if dal.IsMissing(err) {
		return model.Conflict
	}
	if err != nil {
		return err
	}
	if !jsonx.Enum("message", "router_message", "worker_reply", "reply", "result", "blocked", "failed")(kind) {
		return model.Conflict
	}
	source, err := dal.CollabObject(raw)
	if err != nil {
		return err
	}
	if worker == "" {
		if kind == "worker_reply" || kind == "message" && jsonx.Str(source, "worker_id") != "" {
			return model.Conflict
		}
	} else {
		owner, err := c.quoteWorker(kind, stream, source)
		if err != nil {
			return err
		}
		if owner != worker {
			return model.Conflict
		}
	}
	for _, key := range []string{"text", "summary", "instruction", "reason"} {
		if text := strings.Join(strings.Fields(jsonx.Str(source, key)), " "); text != "" {
			const limit = 240
			if runes := []rune(text); len(runes) > limit {
				text = string(runes[:limit-1]) + "…"
			}
			message["reply_to"] = model.Object{"cursor": cursor, "text": text}
			return nil
		}
	}
	return model.Conflict
}

func (c *request) quoteWorker(kind, stream string, source model.Object) (string, error) {
	if worker := jsonx.Str(source, "worker_id"); worker != "" {
		return worker, nil
	}
	if taskID, ok := strings.CutPrefix(stream, "task:"); ok {
		task, err := dal.CollabGet(c.Tx, dal.Tasks, taskID)
		if err != nil && err != model.NotFound {
			return "", err
		}
		if task["space_id"] == c.Params["space"] {
			return jsonx.Str(task, "worker_id"), nil
		}
	}
	if item := jsonx.Str(source, "item_id"); kind == "reply" && item != "" {
		question, err := c.Dependencies.NoticeEvent(item)
		if err != nil && err != model.NotFound {
			return "", err
		}
		if question["kind"] == "question" && question["space_id"] == c.Params["space"] {
			return jsonx.Str(question, "worker_id"), nil
		}
	}
	return "", nil
}
