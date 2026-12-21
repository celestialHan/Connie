package dal

import (
	"database/sql"

	"connie/internal/infra/jsonx"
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
	Space       string
	Worker      any
	Epoch       int64
	Task        string
	Router      bool
	Cooperative bool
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

// Current mail excludes dedicated approval reviews and withdrawn cooperative
// assignments. Explicit history and item lookups keep the original audit trail.
func (i Inbox) current() (string, []any) {
	filter, args := i.filter()
	if i.Router {
		filter += ` AND NOT (coalesce(json_extract(e.data,'$.notification_only'),0)=1
			AND coalesce(json_extract(e.data,'$.approval_id'),'')!='')`
	}
	if i.Cooperative {
		filter += ` AND (e.kind IN ('message','reply','cancel') OR (e.kind='task' AND EXISTS (
			SELECT 1 FROM collab_task t WHERE t.id=json_extract(e.data,'$.task.task_id')
			AND json_extract(t.data,'$.state')='accepted' AND coalesce(json_extract(t.data,'$.cancel_requested'),0)=0)))`
	}
	return filter, args
}

// The watermark is an acceleration of the read log. A task token can see
// only a subset of the mailbox, so it must never supply the shared watermark.
func (i Inbox) watermark(tx *sql.Tx) (int64, error) {
	if i.Task != "" {
		return 0, nil
	}
	var cursor int64
	err := tx.QueryRow(`SELECT COALESCE(MAX(read_cursor),0) FROM collab_inbox_cursor
		WHERE space_id=? AND worker_id=coalesce(?,'') AND membership_epoch=?`, i.Space, i.Worker, i.Epoch).Scan(&cursor)
	return cursor, err
}

func AdvanceInbox(tx *sql.Tx, inbox Inbox) error {
	// Authorization already checked the exact item. Compute the prefix across
	// the whole membership, including unrelated tasks that may still be unread.
	inbox.Task = ""
	summary, err := InboxSummary(tx, inbox, "")
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO collab_inbox_cursor(space_id,worker_id,membership_epoch,read_cursor)
		VALUES(?,coalesce(?,''),?,?) ON CONFLICT(space_id,worker_id,membership_epoch)
		DO UPDATE SET read_cursor=max(read_cursor,excluded.read_cursor)`, inbox.Space, inbox.Worker, inbox.Epoch, summary["read_cursor"])
	return err
}

// Per-item acknowledgements are the durable read log. Project its contiguous
// prefix within the caller's scope so out-of-order reads never skip a hole.
func InboxSummary(tx *sql.Tx, inbox Inbox, item string) (jsonx.Object, error) {
	filter, args := inbox.current()
	cursor, err := inbox.watermark(tx)
	if err != nil {
		return nil, err
	}
	var read, latest, first, count, included int64
	err = tx.QueryRow(`WITH mail AS MATERIALIZED (
		SELECT e.cursor, json_extract(e.data,'$.work_id') id, `+InboxRead+` seen`+filter+` AND e.cursor>?
	), pending AS (SELECT MIN(cursor) first, COUNT(*) n FROM mail WHERE NOT seen)
	SELECT COALESCE((SELECT MAX(cursor) FROM mail WHERE first IS NULL OR cursor<first),0),
		COALESCE((SELECT MAX(cursor) FROM mail),0), COALESCE(first,0), n,
		EXISTS(SELECT 1 FROM mail WHERE NOT seen AND id=?) FROM pending`, append(args, cursor, item)...).
		Scan(&read, &latest, &first, &count, &included)
	if err != nil {
		return nil, err
	}
	// A batch can acknowledge several PMO messages during one turn. Only the
	// trigger receives automatic writeback. Check the others in this space.
	var pendingReply bool
	if inbox.Router && item != "" && included == 0 {
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_event e
			WHERE e.space_id=? AND e.stream=? AND e.seq=1 AND e.kind='message'
			AND json_extract(e.data,'$.target_role')='router' AND json_extract(e.data,'$.message_id')=?
			AND NOT EXISTS(SELECT 1 FROM collab_event r WHERE r.stream=? AND r.seq=1))`,
			inbox.Space, "message:"+item, item, "router-reply:"+item).Scan(&pendingReply)
		if err != nil {
			return nil, err
		}
	}
	return jsonx.Object{"read_cursor": max(cursor, read), "latest_cursor": max(cursor, latest), "first_unread": first,
		"unread_count": count, "item_unread": included == 1, "reply_pending": pendingReply}, nil
}

func UnreadInboxPage(tx *sql.Tx, inbox Inbox) ([]jsonx.Object, error) {
	filter, args := inbox.current()
	cursor, err := inbox.watermark(tx)
	if err != nil {
		return nil, err
	}
	return CollabRows(tx, inboxItemProjection+filter+` AND e.cursor>? AND NOT `+InboxRead+` ORDER BY e.cursor LIMIT 51`, append(args, cursor)...)
}

func FindInboxItem(tx *sql.Tx, inbox Inbox, item string) *sql.Row {
	filter, args := inbox.filter()
	return tx.QueryRow(inboxItemProjection+filter+` AND json_extract(e.data,'$.work_id')=?`, append(args, item)...)
}

func FindInboxStream(tx *sql.Tx, inbox Inbox, item string) *sql.Row {
	filter, args := inbox.filter()
	return tx.QueryRow(`SELECT e.stream, COALESCE(json_extract(e.data,'$.router_only'),0)`+filter+` AND json_extract(e.data,'$.work_id')=?`, append(args, item)...)
}

func InboxPage(tx *sql.Tx, inbox Inbox, after int64) ([]jsonx.Object, error) {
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
