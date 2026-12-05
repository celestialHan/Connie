package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"connie/internal/local/collabclient"
	"connie/internal/local/localstore"
)

type outgoing struct {
	ID       string                     `json:"id"`
	Claim    string                     `json:"claim_id,omitempty"`
	Work     string                     `json:"work_id,omitempty"`
	Payload  map[string]json.RawMessage `json:"payload"`
	State    string                     `json:"state,omitempty"`
	Attempts int                        `json:"attempts,omitempty"`
	Next     int64                      `json:"next_attempt_at,omitempty"`
}

func (d *Daemon) flush(ctx context.Context) error {
	for range 24 {
		rows, err := d.Store.ReadyOutbox(time.Now())
		if err != nil || len(rows) == 0 {
			return err
		}
		record := rows[0]
		var msg outgoing
		if err := json.Unmarshal(record.JSON, &msg); err != nil {
			return err
		}
		path := d.path() + "/receipts"
		if msg.Claim != "" {
			path = collabclient.Route("claims", msg.Claim, "events")
		}
		body := make(object, len(msg.Payload))
		for key, value := range msg.Payload {
			body[key] = value
		}
		var ack struct {
			Last int64  `json:"last_seq"`
			Work string `json:"work_id"`
		}
		sendErr := d.post(ctx, path, record.ID, body, &ack)
		if sendErr == nil {
			var seq int64
			_ = json.Unmarshal(msg.Payload["seq"], &seq)
			if msg.Claim != "" && (seq <= 0 || ack.Last < seq) || msg.Claim == "" && ack.Work != msg.Work {
				sendErr = errors.New("unconfirmed outbox ACK")
			}
		}
		if sendErr == nil {
			err = d.Store.Transaction(func(t *localstore.Tx) error {
				if err := t.Save(localstore.Events, record.ID, object{"claim_id": msg.Claim, "work_id": msg.Work, "last_seq": ack.Last}); err != nil {
					return err
				}
				return t.Remove(localstore.Outbox, record.ID)
			})
		} else {
			msg.Attempts++
			msg.State = "retry"
			delay := min(500*time.Millisecond*(1<<min(msg.Attempts, 6)), 30*time.Second)
			var fault *collabclient.HTTPError
			if errors.As(sendErr, &fault) {
				delay = max(delay, fault.RetryAfter)
				if slices.Contains([]int{400, 403, 404, 410, 413, 422}, fault.Status) ||
					fault.Status == 409 && fault.Code != "not_ready" && fault.Code != "sequence_gap" {
					msg.State = "quarantined"
				}
			}
			msg.Next = time.Now().Add(delay).UnixMilli()
			err = d.Store.Transaction(func(t *localstore.Tx) error {
				if err := t.Save(localstore.Outbox, record.ID, msg); err != nil {
					return err
				}
				return t.Save(localstore.Diagnostics, "delivery:"+digest([]byte(record.ID)), object{
					"stage": msg.State, "attempts": msg.Attempts, "next_attempt_at": msg.Next,
				})
			})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *Daemon) persist(table localstore.Table, r row) error {
	return d.Store.Transaction(func(t *localstore.Tx) error {
		if table == localstore.Router && r.State != "completed" {
			var current row
			_, err := t.Get(table, r.ID, &current)
			if err != nil || current.Claim == r.Claim && current.State == "completed" {
				return err
			}
		}
		return t.Save(table, r.ID, r)
	})
}

func (d *Daemon) get(table localstore.Table, id string) (r row, found bool, err error) {
	err = d.Store.Transaction(func(t *localstore.Tx) error { var e error; found, e = t.Get(table, id, &r); return e })
	return
}

func (d *Daemon) stage(table localstore.Table, r row, kind string, evidence object) error {
	return d.Store.Transaction(func(t *localstore.Tx) error {
		var current row
		exists, err := t.Get(table, r.ID, &current)
		if err != nil {
			return err
		}
		if exists && current.Claim == r.Claim {
			if table == localstore.Router && current.State == "completed" {
				return nil
			}
			r.Seq = max(r.Seq, current.Seq)
		}
		r.Seq++
		id := r.Claim + ":" + strconv.FormatInt(r.Seq, 10)
		if err := t.Save(table, r.ID, r); err != nil {
			return err
		}
		return t.Save(localstore.Outbox, id, object{"id": id, "claim_id": r.Claim,
			"payload": object{"seq": r.Seq, "kind": kind, "evidence": evidence}})
	})
}
