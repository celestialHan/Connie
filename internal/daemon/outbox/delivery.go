package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/store"
	"connie/internal/serverapi"
)

type object = map[string]any

type sender struct {
	*auth.Client
	Store       *store.Store
	acknowledge func(ack ClaimAck)

	mu      sync.Mutex
	sending map[string]chan struct{}
}

type outgoing struct {
	ID       string                     `json:"id"`
	Claim    string                     `json:"claim_id,omitempty"`
	Work     string                     `json:"work_id,omitempty"`
	Payload  map[string]json.RawMessage `json:"payload"`
	State    string                     `json:"state,omitempty"`
	Attempts int                        `json:"attempts,omitempty"`
	Next     int64                      `json:"next_attempt_at,omitempty"`
}

func (d *sender) flush(ctx context.Context) error {
	return d.flushReady(ctx, "")
}

// A delayed retry, quarantine or exhausted batch all leave no ready rows.
// Only the matching durable ACK authorizes the caller to continue.
func (d *sender) flushClaim(ctx context.Context, claim string, seq int64) error {
	if claim == "" || seq <= 0 {
		return ErrUnconfirmed
	}
	// A resumed handoff need not wait for newer events on the same claim.
	confirmed, err := d.Store.EventAcknowledged(claim, seq)
	if err != nil || confirmed {
		return err
	}
	if err := d.flushReady(ctx, claim); err != nil {
		return err
	}
	confirmed, err = d.Store.EventAcknowledged(claim, seq)
	if err != nil {
		return err
	}
	if !confirmed {
		return ErrUnconfirmed
	}
	return nil
}

// A background flush may already own the same head. Never hold mu over HTTP.
func (d *sender) flushReady(ctx context.Context, claim string) error {
	for range 24 {
		if err := ctx.Err(); err != nil {
			return err
		}
		d.mu.Lock()
		rows, err := d.Store.ReadyOutboxFor(time.Now(), claim)
		if err != nil || len(rows) == 0 {
			d.mu.Unlock()
			return err
		}
		// Independent keys may proceed while a startup sends its own head.
		if claim == "" {
			for len(rows) > 0 && d.sending[rows[0].ID] != nil {
				rows = rows[1:]
			}
			if len(rows) == 0 {
				d.mu.Unlock()
				return nil
			}
		}
		record := rows[0]
		if done := d.sending[record.ID]; done != nil {
			d.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-done:
				continue
			}
		}
		if d.sending == nil {
			d.sending = make(map[string]chan struct{})
		}
		done := make(chan struct{})
		d.sending[record.ID] = done
		d.mu.Unlock()

		err = d.send(ctx, record)
		d.mu.Lock()
		delete(d.sending, record.ID)
		close(done)
		d.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *sender) send(ctx context.Context, record store.Record) error {
	var err error
	var msg outgoing
	if err := json.Unmarshal(record.JSON, &msg); err != nil {
		return err
	}
	path := d.Path() + "/receipts"
	if msg.Claim != "" {
		path = serverapi.Route("claims", msg.Claim, "events")
	}
	body := make(object, len(msg.Payload))
	for key, value := range msg.Payload {
		body[key] = value
	}
	var ack struct {
		Last int64  `json:"last_seq"`
		Work string `json:"work_id"`
	}
	sendErr := d.Post(ctx, path, record.ID, body, &ack)
	if sendErr == nil {
		var seq int64
		_ = json.Unmarshal(msg.Payload["seq"], &seq)
		if msg.Claim != "" && (seq <= 0 || ack.Last < seq) || msg.Claim == "" && ack.Work != msg.Work {
			sendErr = errors.New("unconfirmed outbox ACK")
		}
	}
	if sendErr == nil {
		err = d.Store.Transaction(func(t *store.Tx) error {
			if err := t.Save(store.Events, record.ID, object{"claim_id": msg.Claim, "work_id": msg.Work, "last_seq": ack.Last}); err != nil {
				return err
			}
			return t.Remove(store.Outbox, record.ID)
		})
		if err == nil && msg.Claim != "" && d.acknowledge != nil {
			var kind string
			_ = json.Unmarshal(msg.Payload["kind"], &kind)
			d.acknowledge(ClaimAck{Claim: msg.Claim, Kind: kind, Retried: msg.Attempts > 0})
		}
	} else {
		msg.Attempts++
		msg.State = "retry"
		delay := min(500*time.Millisecond*(1<<min(msg.Attempts, 6)), 30*time.Second)
		var fault *serverapi.HTTPError
		if errors.As(sendErr, &fault) {
			delay = max(delay, fault.RetryAfter)
			if slices.Contains([]int{400, 403, 404, 410, 413, 422}, fault.Status) ||
				fault.Status == 409 && fault.Code != "not_ready" && fault.Code != "sequence_gap" {
				msg.State = "quarantined"
			}
		}
		msg.Next = time.Now().Add(delay).UnixMilli()
		err = d.Store.Transaction(func(t *store.Tx) error {
			if err := t.Save(store.Outbox, record.ID, msg); err != nil {
				return err
			}
			return t.Save(store.Diagnostics, "delivery:"+auth.Digest([]byte(record.ID)), object{
				"stage": msg.State, "attempts": msg.Attempts, "next_attempt_at": msg.Next,
			})
		})
	}
	return err
}
