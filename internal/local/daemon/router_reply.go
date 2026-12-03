package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
)

const routerReplyPrefix = "router-reply:"

type pendingRouterReply struct {
	host.RouterReply
	RequestID string `json:"request_id"`
	State     string `json:"state"`
	Attempts  int    `json:"attempts,omitempty"`
	Next      int64  `json:"next_attempt_at,omitempty"`
}

func (f hostFacts) SaveRouterReply(reply host.RouterReply) error {
	key := routerReplyPrefix + reply.MessageID
	return f.store.Transaction(func(t *localstore.Tx) error {
		var prior pendingRouterReply
		found, err := t.Get(localstore.Host, key, &prior)
		if err != nil || found {
			return err
		}
		return t.Save(localstore.Host, key, pendingRouterReply{
			RouterReply: reply, State: "pending",
			RequestID: digest([]byte("router-auto-reply:" + reply.Space + ":" + reply.MessageID)),
		})
	})
}

func (f hostFacts) DiagnoseRouterReplyFailure(messageID string) error {
	return f.store.Transaction(func(t *localstore.Tx) error {
		return t.Save(localstore.Diagnostics, routerReplyPrefix+"save:"+digest([]byte(messageID)), object{
			"state": "quarantined",
		})
	})
}

func (d *Daemon) flushRouterReplies(ctx context.Context) error {
	rows, err := d.Store.ReadyRouterReplies(time.Now())
	if err != nil {
		return err
	}
	for _, record := range rows {
		var reply pendingRouterReply
		if err := json.Unmarshal(record.JSON, &reply); err != nil {
			return err
		}
		router, found, err := d.get(localstore.Router, reply.Space)
		if err != nil {
			return err
		}
		var status int
		if !found || router.State == "completed" || router.Claim != reply.Claim {
			reply.State = "skipped"
		} else {
			reply.State, err = d.sendRouterReply(ctx, reply)
			if err != nil {
				status = reply.handleError(err)
			}
		}
		if err := d.Store.Transaction(func(t *localstore.Tx) error {
			if err := t.Save(localstore.Host, record.ID, reply); err != nil {
				return err
			}
			if reply.State == "quarantined" {
				return t.Save(localstore.Diagnostics, "router-reply:"+digest([]byte(record.ID)), object{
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

func (d *Daemon) sendRouterReply(ctx context.Context, reply pendingRouterReply) (string, error) {
	fields := object{"role": "router", "space_id": reply.Space, "claim_id": reply.Claim}
	send := func(refresh bool) (string, error) {
		grant, err := d.roleCredential(ctx, fields, refresh)
		if err != nil {
			return "", err
		}
		var log struct {
			Items []struct {
				Kind string
				Data struct {
					ItemID string `json:"item_id"`
				}
			}
		}
		// The reply POST still deduplicates if the log is unavailable or too large.
		if err := d.asRole(ctx, grant.Token, http.MethodGet, collabclient.Route("spaces", reply.Space, "log"), "", nil, &log); err == nil {
			for _, item := range log.Items {
				if (item.Kind == "reply" || item.Kind == "router_reply_closed") && item.Data.ItemID == reply.MessageID {
					return "skipped", nil
				}
			}
		}
		path := collabclient.Route("spaces", reply.Space, "messages", reply.MessageID, "replies")
		body := object{"text": reply.Text}
		if reply.Outcome != "" {
			body = object{"outcome": reply.Outcome}
		}
		if err := d.asRole(ctx, grant.Token, http.MethodPost, path, reply.RequestID, body, nil); err != nil {
			return "", err
		}
		return "sent", nil
	}
	state, err := send(false)
	var fault *collabclient.HTTPError
	if errors.As(err, &fault) && (fault.Status == http.StatusUnauthorized || fault.Status == http.StatusForbidden) {
		return send(true)
	}
	return state, err
}

func (reply *pendingRouterReply) handleError(err error) int {
	reply.State = "pending"
	var fault *collabclient.HTTPError
	if errors.As(err, &fault) {
		switch fault.Status {
		case 403, 409:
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
