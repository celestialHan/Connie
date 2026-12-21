package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/serverapi"
)

type replyStore interface {
	GetExecution(table store.Table, id string) (model.Execution, bool, error)
	NextReply() (time.Time, error)
	Transaction(apply func(tx *store.Tx) error) error
	ReadyReplies(now time.Time) ([]store.Record, error)
}

type replyQueue struct {
	store  replyStore
	client *auth.Client
	wake   chan struct{}

	mu      sync.Mutex
	pending int
	stop    chan struct{}
	closed  bool
	retries sync.WaitGroup
}

const (
	replyPrefix       = "router-reply:"
	maxPendingReplies = 8
	maxSaveAttempts   = 3
)

type pendingReply struct {
	model.AgentReply
	RequestID string `json:"request_id"`
	State     string `json:"state"`
	Attempts  int    `json:"attempts,omitempty"`
	Next      int64  `json:"next_attempt_at,omitempty"`
}

func newReplyQueue(db *store.Store, client *auth.Client) *replyQueue {
	return &replyQueue{store: db, client: client, wake: make(chan struct{}, 1)}
}

func (d *replyQueue) active(reply *pendingReply) (bool, error) {
	// A Worker reply can outlive its turn. The server checks the original
	// message, session and membership epoch on every submission.
	if reply.Worker != "" {
		return true, nil
	}
	r, found, err := d.store.GetExecution(store.Router, reply.Space)
	if err != nil || !found || r.State == "completed" || r.Claim != reply.Claim {
		return false, err
	}
	// Recovery can still be waiting for the server to accept its reconcile event.
	if r.CredentialPending || r.PendingStartSeq != 0 || r.State != "running" {
		return false, runtime.ErrUnavailable
	}
	return true, nil
}

// The Agent host serializes turn admission and handoff. Each active turn needs
// room for its final reply even if the next database write fails.
func (d *replyQueue) CanAcceptReply(active int) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.closed && active+d.pending < maxPendingReplies
}

func (d *replyQueue) RecordReply(reply model.AgentReply) {
	if d.save(reply) == nil {
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		_ = d.diagnoseSaveFailure(reply.MessageID)
		return
	}
	defer d.mu.Unlock()
	if d.stop == nil {
		d.stop = make(chan struct{})
	}
	d.pending++
	d.retries.Go(func() {
		d.retrySave(reply)
		d.mu.Lock()
		d.pending--
		d.mu.Unlock()
	})
}

// Only failed writes need a timer. After the final attempt, keep the slot
// until a redacted diagnostic is durable, without resubmitting the reply.
func (d *replyQueue) retrySave(reply model.AgentReply) {
	attempts := 1
	delay := 500 * time.Millisecond
	for {
		stopping := false
		select {
		case <-d.stop:
			stopping = true
		case <-time.After(delay):
		}
		if attempts < maxSaveAttempts {
			attempts++
			if d.save(reply) == nil {
				return
			}
		}
		if attempts == maxSaveAttempts || stopping {
			if d.diagnoseSaveFailure(reply.MessageID) == nil || stopping {
				return
			}
		}
		delay = min(2*delay, 30*time.Second)
	}
}

// Close interrupts backoff for a final local write before the database closes.
func (d *replyQueue) Close() {
	d.mu.Lock()
	if !d.closed && d.stop != nil {
		close(d.stop)
	}
	d.closed = true
	d.mu.Unlock()
	d.retries.Wait()
}

func (d *replyQueue) save(reply model.AgentReply) error {
	prefix, requestPrefix := replyPrefix, "router-auto-reply:"
	if reply.Worker != "" {
		prefix, requestPrefix = "worker-reply:", "worker-auto-reply:"
	}
	key := prefix + reply.MessageID
	err := d.store.Transaction(func(t *store.Tx) error {
		var prior pendingReply
		found, err := t.Get(store.Host, key, &prior)
		if err != nil || found {
			return err
		}
		return t.Save(store.Host, key, pendingReply{
			AgentReply: reply, State: "pending",
			RequestID: auth.Digest([]byte(requestPrefix + reply.Space + ":" + reply.MessageID)),
		})
	})
	if err == nil {
		select {
		case d.wake <- struct{}{}:
		default:
		}
	}
	return err
}

func (d *replyQueue) diagnoseSaveFailure(messageID string) error {
	return d.store.Transaction(func(t *store.Tx) error {
		return t.Save(store.Diagnostics, replyPrefix+"save:"+auth.Digest([]byte(messageID)), object{
			"state": "quarantined",
		})
	})
}

func (d *replyQueue) flush(ctx context.Context) error {
	rows, err := d.store.ReadyReplies(time.Now())
	if err != nil {
		return err
	}
	for _, record := range rows {
		var reply pendingReply
		if err := json.Unmarshal(record.JSON, &reply); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := d.active(&reply)
		var status int
		switch {
		case errors.Is(err, runtime.ErrUnavailable):
			reply.Next = time.Now().Add(time.Second).UnixMilli()
		case err != nil:
			return err
		case !current:
			reply.State = "skipped"
		default:
			reply.State, err = sendReply(ctx, d.client, reply)
			if err != nil {
				status = reply.handleError(err)
			}
		}
		if err := d.store.Transaction(func(t *store.Tx) error {
			if err := t.Save(store.Host, record.ID, reply); err != nil {
				return err
			}
			if reply.State == "quarantined" {
				return t.Save(store.Diagnostics, replyPrefix+auth.Digest([]byte(record.ID)), object{
					"state": reply.State, "http_status": status,
				})
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func sendReply(ctx context.Context, d *auth.Client, reply pendingReply) (string, error) {
	body := object{"text": reply.Text}
	if reply.Outcome != "" {
		body = object{"outcome": reply.Outcome}
	}
	if reply.Worker != "" {
		path := serverapi.Route("spaces", reply.Space, "workers", reply.Worker, "messages", reply.MessageID, "replies")
		body["session_id"], body["membership_epoch"] = reply.Session, reply.MemberEpoch
		if err := d.Post(ctx, path, reply.RequestID, body, nil); err != nil {
			return "", err
		}
		return "sent", nil
	}
	return auth.WithRouterCredential(ctx, d, reply.Space, reply.Claim, func(token string) (string, error) {
		var log struct {
			Items []struct {
				Kind string
				Data struct {
					ItemID string `json:"item_id"`
				}
			}
		}
		// The reply POST still deduplicates if the log is unavailable or too large.
		if err := d.AsRole(ctx, token, http.MethodGet, serverapi.Route("spaces", reply.Space, "log"), "", nil, &log); err == nil {
			for _, item := range log.Items {
				if (item.Kind == "reply" || item.Kind == "router_reply_closed") && item.Data.ItemID == reply.MessageID {
					return "skipped", nil
				}
			}
		}
		path := serverapi.Route("spaces", reply.Space, "messages", reply.MessageID, "replies")
		if err := d.AsRole(ctx, token, http.MethodPost, path, reply.RequestID, body, nil); err != nil {
			return "", err
		}
		return "sent", nil
	})
}

func (reply *pendingReply) handleError(err error) int {
	reply.State = "pending"
	var fault *serverapi.HTTPError
	if errors.As(err, &fault) {
		switch fault.Status {
		case 403:
			// A send can race a change of claim or credential.
			// Retry with a fresh claim check before treating denial as permanent.
			if reply.Attempts == 0 {
				break
			}
			fallthrough
		case 409:
			reply.State = "skipped"
			return fault.Status
		case 400, 404, 410, 413, 422:
			reply.State = "quarantined"
			return fault.Status
		}
	}
	reply.Attempts++
	delay := min(500*time.Millisecond*(1<<min(reply.Attempts, 6)), 30*time.Second)
	if fault != nil {
		delay = max(delay, fault.RetryAfter)
	}
	reply.Next = time.Now().Add(delay).UnixMilli()
	return 0
}
