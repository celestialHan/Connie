package dal

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"connie/internal/infra/privatefs"
	"connie/internal/server/model"

	_ "modernc.org/sqlite"
)

type FeishuJournal struct {
	db      *sql.DB
	binding string
}

const entryFields = `id,incoming,request,connie_id,reply_id,reply_text,sent_id,received_reaction,
 accepted_at,first_send,retry_at,reaction_retry_at,reply_offset,stop_reason,done_reaction`

func OpenFeishuJournal(path, binding string) (*FeishuJournal, error) {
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
	return &FeishuJournal{db: db, binding: binding}, nil
}

func (j *FeishuJournal) Accept(ctx context.Context, id string, data []byte, now time.Time) (bool, error) {
	result, err := j.db.ExecContext(ctx, `INSERT INTO feishu_message(id,binding,incoming,accepted_at)
 VALUES(?,?,?,?) ON CONFLICT(id) DO NOTHING`, id, j.binding, data, now.UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (j *FeishuJournal) selectEntries(ctx context.Context, filter string, args ...any) ([]model.FeishuEntry, error) {
	rows, err := j.db.QueryContext(ctx, `SELECT `+entryFields+` FROM feishu_message WHERE binding=? AND `+filter+
		` ORDER BY accepted_at,id LIMIT 8`, append([]any{j.binding}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []model.FeishuEntry
	for rows.Next() {
		var e model.FeishuEntry
		if err := rows.Scan(&e.ID, &e.Incoming, &e.Request, &e.ConnieID, &e.ReplyID, &e.ReplyText, &e.SentID,
			&e.ReceivedReaction, &e.AcceptedAt, &e.FirstSend, &e.RetryAt, &e.ReactionRetryAt, &e.Offset,
			&e.StopReason, &e.DoneReaction); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}

func (j *FeishuJournal) update(ctx context.Context, id, assignment string, args ...any) error {
	_, err := j.db.ExecContext(ctx, `UPDATE feishu_message SET `+assignment+` WHERE binding=? AND id=?`,
		append(args, j.binding, id)...)
	return err
}

func (j *FeishuJournal) Cursor(ctx context.Context) (int64, error) {
	var cursor int64
	err := j.db.QueryRowContext(ctx, `SELECT cursor FROM feishu_cursor WHERE binding=?`, j.binding).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return cursor, err
}

func (j *FeishuJournal) ApplyReplies(ctx context.Context, cursor int64, updates []FeishuUpdate) error {
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, change := range updates {
		if change.StopReason != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE feishu_message SET stop_reason=?,reaction_retry_at=0
 WHERE binding=? AND connie_id=? AND stop_reason='' AND reply_id=''`,
				change.StopReason, j.binding, change.MessageID); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE feishu_message SET reply_id=?,reply_text=?
 WHERE binding=? AND connie_id=? AND stop_reason='' AND reply_id=''`,
			change.ReplyID, change.Text, j.binding, change.MessageID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO feishu_cursor(binding,cursor) VALUES(?,?)
 ON CONFLICT(binding) DO UPDATE SET cursor=excluded.cursor`, j.binding, cursor); err != nil {
		return err
	}
	return tx.Commit()
}

type FeishuUpdate struct{ MessageID, StopReason, ReplyID, Text string }

func (j *FeishuJournal) Bind(binding string) *FeishuJournal {
	return &FeishuJournal{db: j.db, binding: binding}
}

func (j *FeishuJournal) Close() error { return j.db.Close() }

func (j *FeishuJournal) FindMessage(ctx context.Context, id string) (model.FeishuEntry, error) {
	entries, err := j.selectEntries(ctx, "id=?", id)
	if err != nil {
		return model.FeishuEntry{}, err
	}
	if len(entries) == 0 {
		return model.FeishuEntry{}, sql.ErrNoRows
	}
	return entries[0], nil
}

func (j *FeishuJournal) StopDelivery(ctx context.Context, id, reason string) error {
	return j.update(ctx, id, "stop_reason=?,reaction_retry_at=0", reason)
}

func (j *FeishuJournal) HasPendingSubmission(ctx context.Context) (bool, error) {
	var uncertain bool
	err := j.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM feishu_message
 WHERE binding=? AND connie_id='' AND stop_reason='' AND length(request)>0)`, j.binding).Scan(&uncertain)
	return uncertain, err
}

func (j *FeishuJournal) PendingSubmissions(ctx context.Context) ([]model.FeishuEntry, error) {
	return j.selectEntries(ctx, `connie_id='' AND stop_reason=''`)
}

func (j *FeishuJournal) PendingReplies(ctx context.Context, now int64) ([]model.FeishuEntry, error) {
	return j.selectEntries(ctx, `reply_id!='' AND sent_id='' AND stop_reason='' AND retry_at<=?`, now)
}

func (j *FeishuJournal) PendingReactions(ctx context.Context, now, ago int64, disabled bool) ([]model.FeishuEntry, error) {
	return j.selectEntries(ctx, `reaction_retry_at<=? AND (
 (? AND sent_id!='' AND done_reaction=0) OR
 (received_reaction!='' AND (sent_id!='' OR stop_reason!='' OR accepted_at<=? OR ?)) OR
 (? AND sent_id='' AND stop_reason='' AND received_reaction='' AND accepted_at>?))`, now, !disabled, ago, disabled, !disabled, ago)
}

func (j *FeishuJournal) SaveRequest(ctx context.Context, id string, data []byte) error {
	return j.update(ctx, id, "request=?", data)
}

func (j *FeishuJournal) RetryDelivery(ctx context.Context, id string, at int64) error {
	return j.update(ctx, id, "retry_at=?", at)
}

func (j *FeishuJournal) MarkSubmitted(ctx context.Context, id string, messageID string) error {
	return j.update(ctx, id, "connie_id=?,retry_at=0", messageID)
}

func (j *FeishuJournal) MarkSending(ctx context.Context, id string, at int64) error {
	return j.update(ctx, id, "first_send=?", at)
}

func (j *FeishuJournal) MarkSent(ctx context.Context, id string, sentID string, offset int) error {
	return j.update(ctx, id, "sent_id=?,reply_offset=?,retry_at=0,reaction_retry_at=0", sentID, offset)
}

func (j *FeishuJournal) AdvanceReply(ctx context.Context, id string, offset int) error {
	return j.update(ctx, id, "reply_offset=?,first_send=0,retry_at=0", offset)
}

func (j *FeishuJournal) RetryReaction(ctx context.Context, id string, at int64) error {
	return j.update(ctx, id, "reaction_retry_at=?", at)
}

func (j *FeishuJournal) ClearReaction(ctx context.Context, id string) error {
	return j.update(ctx, id, "received_reaction='',reaction_retry_at=0")
}

func (j *FeishuJournal) MarkReacted(ctx context.Context, id string) error {
	return j.update(ctx, id, "done_reaction=1,reaction_retry_at=0")
}

func (j *FeishuJournal) SaveReaction(ctx context.Context, id string, reaction string) error {
	return j.update(ctx, id, "received_reaction=?,reaction_retry_at=0", reaction)
}
