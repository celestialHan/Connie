package dal

import (
	"database/sql"

	"connie/internal/pkg/wirejson"
)

const cooperativeDeliveryData = `CASE WHEN e.kind IN ('message','reply') AND ` + InboxRecipient + ` IS NOT NULL
  AND ` + InboxRead + ` THEN json_set(e.data,'$.delivery_state','read') ELSE e.data END`
const inboxData = `CASE WHEN ` + InboxRead + ` THEN json_set(` + inboxTaskData + `,'$.read',json('true'))
  ELSE ` + inboxTaskData + ` END`
const inboxTaskData = `CASE WHEN e.kind='task' THEN COALESCE(
  (SELECT json_set(e.data,'$.task.state',t.data -> '$.state',
                         '$.task.queued',t.data -> '$.queued',
                         '$.task.cancel_requested',t.data -> '$.cancel_requested')
   FROM collab_task t WHERE t.id=json_extract(e.data,'$.task.task_id')), e.data)
  ELSE ` + cooperativeDeliveryData + ` END`

type Inbox struct {
	Space  string
	Worker any
	Epoch  int64
	Task   string
	Router bool
}

func (i Inbox) filter() (string, []any) {
	filter := ` FROM collab_event e WHERE e.space_id=? AND `
	if i.Router {
		return filter + RouterInboxEvent, []any{i.Space}
	}
	return filter + InboxRecipient + `=? AND ` + InboxEpoch + `=?
      AND (?='' OR COALESCE(json_extract(e.data,'$.task.task_id'),json_extract(e.data,'$.task_id'))=?)`,
		[]any{i.Space, i.Worker, i.Epoch, i.Task, i.Task}
}

const inboxItemProjection = `SELECT json_object('cursor',e.cursor,'kind',e.kind,'data',json(` + inboxData + `))`

func FindInboxItem(tx *sql.Tx, inbox Inbox, item string) *sql.Row {
	filter, args := inbox.filter()
	return tx.QueryRow(inboxItemProjection+filter+` AND json_extract(e.data,'$.work_id')=?`, append(args, item)...)
}

func FindInboxStream(tx *sql.Tx, inbox Inbox, item string) *sql.Row {
	filter, args := inbox.filter()
	return tx.QueryRow(`SELECT e.stream, COALESCE(json_extract(e.data,'$.router_only'),0)`+filter+` AND json_extract(e.data,'$.work_id')=?`, append(args, item)...)
}

func InboxPage(tx *sql.Tx, inbox Inbox, after int64) ([]wirejson.Object, error) {
	filter, args := inbox.filter()
	return CollabRows(tx, inboxItemProjection+filter+` AND e.cursor>? ORDER BY e.cursor LIMIT 51`, append(args, after)...)
}

// FindConversationReference accepts mail from either inbox in the same
// membership. Router-private notices and PMO user messages are excluded.
func FindConversationReference(tx *sql.Tx, space, worker string, epoch int64, item string) *sql.Row {
	return tx.QueryRow(`SELECT 1 FROM collab_event WHERE space_id=? AND seq=1 AND stream='notice:'||?
		AND json_extract(data,'$.work_id')=?
		AND COALESCE(json_extract(data,'$.router_only'),0)=0
		AND (
		  (kind='question' AND json_extract(data,'$.worker_id')=? AND COALESCE(json_extract(data,'$.question_epoch'),1)=?)
		  OR (kind='message' AND json_extract(data,'$.target_role')='router'
		    AND json_extract(data,'$.sender_role')='worker' AND json_extract(data,'$.worker_id')=? AND `+InboxEpoch+`=?)
		  OR (kind IN ('message','reply') AND `+InboxRecipient+`=? AND `+InboxEpoch+`=?
		    AND COALESCE(json_extract(data,'$.sender_role'),'router')='router')
		)`, space, item, item, worker, epoch, worker, epoch, worker, epoch)
}
