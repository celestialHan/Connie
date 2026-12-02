package feishuim

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"connie/server/internal/privatefs"

	_ "modernc.org/sqlite"
)

type journal struct {
	db      *sql.DB
	binding string
}

type entry struct {
	ID, ConnieID, ReplyID, ReplyText, SentID, ReceivedReaction string
	Incoming, Request                                          json.RawMessage
	AcceptedAt, FirstSend, RetryAt, ReactionRetryAt            int64
	Offset                                                     int
	DoneReaction                                               bool
	StopReason                                                 string
}

const entryFields = `id,incoming,request,connie_id,reply_id,reply_text,sent_id,received_reaction,
 accepted_at,first_send,retry_at,reaction_retry_at,reply_offset,stop_reason,done_reaction`

func openJournal(path, binding string) (*journal, error) {
	if err := privatefs.CheckDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		f, err := privatefs.Open(path+suffix, os.O_RDONLY, false)
		if err == nil {
			f.Close()
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	f, err := privatefs.Open(path, os.O_CREATE|os.O_RDWR, false)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "_txlock=immediate&_pragma=busy_timeout(1500)&_pragma=synchronous(FULL)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA journal_mode=WAL;
 CREATE TABLE IF NOT EXISTS feishu_message (
 id TEXT PRIMARY KEY, binding TEXT NOT NULL, incoming BLOB NOT NULL, accepted_at INTEGER NOT NULL,
 request BLOB NOT NULL DEFAULT X'', connie_id TEXT NOT NULL DEFAULT '',
 reply_id TEXT NOT NULL DEFAULT '', reply_text TEXT NOT NULL DEFAULT '',
 reply_offset INTEGER NOT NULL DEFAULT 0, first_send INTEGER NOT NULL DEFAULT 0,
 sent_id TEXT NOT NULL DEFAULT '', stop_reason TEXT NOT NULL DEFAULT '', retry_at INTEGER NOT NULL DEFAULT 0,
 received_reaction TEXT NOT NULL DEFAULT '', done_reaction INTEGER NOT NULL DEFAULT 0,
 reaction_retry_at INTEGER NOT NULL DEFAULT 0
 ) STRICT;
 CREATE UNIQUE INDEX IF NOT EXISTS feishu_connie_message ON feishu_message(binding,connie_id) WHERE connie_id!='';
 CREATE INDEX IF NOT EXISTS feishu_message_order ON feishu_message(binding,accepted_at,id);
 CREATE TABLE IF NOT EXISTS feishu_cursor (binding TEXT PRIMARY KEY, cursor INTEGER NOT NULL) STRICT;`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &journal{db: db, binding: binding}, nil
}

func (j *journal) accept(ctx context.Context, id string, incoming message, now time.Time) (bool, error) {
	data, err := json.Marshal(incoming)
	if err != nil {
		return false, err
	}
	result, err := j.db.ExecContext(ctx, `INSERT INTO feishu_message(id,binding,incoming,accepted_at)
 VALUES(?,?,?,?) ON CONFLICT(id) DO NOTHING`, id, j.binding, data, now.UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (j *journal) selectEntries(ctx context.Context, filter string, args ...any) ([]entry, error) {
	rows, err := j.db.QueryContext(ctx, `SELECT `+entryFields+` FROM feishu_message WHERE binding=? AND `+filter+
		` ORDER BY accepted_at,id LIMIT 8`, append([]any{j.binding}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.ID, &e.Incoming, &e.Request, &e.ConnieID, &e.ReplyID, &e.ReplyText, &e.SentID,
			&e.ReceivedReaction, &e.AcceptedAt, &e.FirstSend, &e.RetryAt, &e.ReactionRetryAt, &e.Offset,
			&e.StopReason, &e.DoneReaction); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}

func (j *journal) update(ctx context.Context, id, assignment string, args ...any) error {
	_, err := j.db.ExecContext(ctx, `UPDATE feishu_message SET `+assignment+` WHERE binding=? AND id=?`,
		append(args, j.binding, id)...)
	return err
}

func (j *journal) cursor(ctx context.Context) (int64, error) {
	var cursor int64
	err := j.db.QueryRowContext(ctx, `SELECT cursor FROM feishu_cursor WHERE binding=?`, j.binding).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return cursor, err
}

func (j *journal) queueReplies(ctx context.Context, cursor int64, events []logEntry) error {
	if len(events) == 0 {
		return nil
	}
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, event := range events {
		if event.Cursor <= cursor {
			return errors.New("Connie log cursor did not advance")
		}
		cursor = event.Cursor
		var stoppedMessage, stopReason string
		switch event.Kind {
		case "delivery_receipt":
			if event.Data.DeliveryState == "failed" || event.Data.DeliveryState == "unsupported" {
				stoppedMessage, stopReason = event.Data.MessageID, "delivery_"+event.Data.DeliveryState
			}
		case "router_reply_closed":
			if event.Data.Outcome == "failed" || event.Data.Outcome == "cancelled" || event.Data.Outcome == "no_answer" {
				stoppedMessage, stopReason = event.Data.ItemID, "router_"+event.Data.Outcome
			}
		}
		if stoppedMessage != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE feishu_message SET stop_reason=?,reaction_retry_at=0
 WHERE binding=? AND connie_id=? AND stop_reason='' AND reply_id=''`,
				stopReason, j.binding, stoppedMessage); err != nil {
				return err
			}
		}
		if event.Kind != "reply" || event.Data.ItemID == "" || event.Data.ReplyID == "" || event.Data.Text == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE feishu_message SET reply_id=?,reply_text=?
 WHERE binding=? AND connie_id=? AND stop_reason='' AND reply_id=''`,
			event.Data.ReplyID, event.Data.Text, j.binding, event.Data.ItemID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO feishu_cursor(binding,cursor) VALUES(?,?)
 ON CONFLICT(binding) DO UPDATE SET cursor=excluded.cursor`, j.binding, cursor); err != nil {
		return err
	}
	return tx.Commit()
}
