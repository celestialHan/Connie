package inbox

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/serverapi"
)

func openInbox(t *testing.T, d *service, cfg team.Config) {
	t.Helper()
	svc, shutdown := team.New(cfg)
	t.Cleanup(shutdown)
	d.HandleInboxEvents = svc.HandleInboxEvents
	if err := d.HandleInboxEvents(t.Context(), team.Events{Snapshot: &team.ExecutionSnapshot{Epoch: "epoch"}}); err != nil {
		t.Fatal(err)
	}
}

func submitEntry(t *testing.T, d *service, entry team.Entry) {
	t.Helper()
	callbacks := d.callbacks()
	callbacks.Retry = func() { t.Error("unexpected retry") }
	events := team.Events{Projects: map[string][]team.Entry{entry.Space: {entry}}, Inbox: callbacks}
	if err := d.HandleInboxEvents(t.Context(), events); err != nil {
		t.Fatal(err)
	}
	d.WaitForDeliveries()
	synctest.Wait()
}

func TestInterruptedDispatchIsNotReplayed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := daemontest.Store(t)
		d := service{Config: Config{Store: db}}
		w := model.Event{ID: "interrupted", Space: "space", Daemon: "daemon", Kind: "message", TargetRole: "worker", Delivery: "dispatching"}
		openInbox(t, &d, team.Config{Store: db})
		submitEntry(t, &d, team.Entry{Event: w})
		rows, err := db.Rows(store.Inbox)
		if err != nil || len(rows) != 1 || json.Unmarshal(rows[0].JSON, &w) != nil || w.Delivery != "unknown" {
			t.Fatalf("interrupted delivery: %v, %v", rows, err)
		}
		if pending, err := db.PendingInbox(); err != nil || len(pending) != 0 {
			t.Fatalf("delivery queued for replay: %v, %v", pending, err)
		}
		receipts, err := db.Rows(store.Outbox)
		if err != nil || len(receipts) != 1 || receipts[0].ID != "delivery:interrupted:unknown" {
			t.Fatalf("unexpected receipts: %v, %v", receipts, err)
		}
	})
}

type mailboxHost struct {
	team.Host
	mu     sync.Mutex
	inputs []model.Spec
}

func (h *mailboxHost) DeferReminder(spec model.Spec) bool { return false }

func (h *mailboxHost) Probe() runtime.Capabilities {
	return runtime.Capabilities{Backend: "app-server", Exclusive: true}
}

func (h *mailboxHost) Input(ctx context.Context, spec model.Spec, text string, images ...runtime.Image) (model.Evidence, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inputs = append(h.inputs, spec)
	return model.Evidence{Spec: spec, Verified: true}, nil
}

type reminderQueue struct {
	runtime.Service
	session  string
	messages []string
}

func (q *reminderQueue) ResolveReminderTargets(ctx context.Context, agentType string, history runtime.Selection, sessions map[string]string) (map[string]runtime.ReminderTarget, error) {
	if _, ok := sessions[q.session]; !ok {
		return nil, runtime.ErrBinding
	}
	return map[string]runtime.ReminderTarget{q.session: {Thread: "thread"}}, nil
}

func (q *reminderQueue) SendReminder(ctx context.Context, target runtime.ReminderTarget, text string) error {
	if target.Thread != "thread" {
		return runtime.ErrUnavailable
	}
	q.messages = append(q.messages, text)
	return nil
}

func TestInboxDeliversMixedBatchOnce(t *testing.T) {
	checkMixedBatch(t, json.RawMessage(`{"cursor":1,"daemon_id":"daemon","space_id":"space","work_id":"ask","kind":"question","worker_id":"worker","text":"Which?"}`), "")
}

func TestFeishuDeliveryBindsRouterReplyToOriginalMessage(t *testing.T) {
	checkMixedBatch(t, json.RawMessage(`{"cursor":1,"daemon_id":"daemon","space_id":"space","work_id":"ask","kind":"message","target_role":"router","message_id":"ask","origin":{"channel":"feishu"},"text":"Which?"}`), "ask")
}

func checkMixedBatch(t *testing.T, routerEvent json.RawMessage, replyID string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		db := daemontest.Store(t)
		queue := &reminderQueue{Service: runtime.Local(), session: "cs_" + strings.Repeat("a", 64)}
		reads := 0
		client := &auth.Client{ID: "daemon", HTTP: daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == serverapi.Route("tokens") {
				var req struct {
					Session string `json:"session_id"`
					Epoch   int64  `json:"membership_epoch"`
					Mode    string `json:"attach_mode"`
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil {
					t.Error("invalid token request")
				}
				if req.Mode == "" {
					json.NewEncoder(w).Encode(auth.Credential{Token: "router-token", Epoch: "epoch", Expires: time.Now().Add(time.Hour).UnixMilli()})
					return
				}
				if req.Session != queue.session || req.Epoch != 2 || req.Mode != "cooperative" {
					t.Error("unexpected member credential request")
				}
				json.NewEncoder(w).Encode(auth.Credential{Token: "member-token", Epoch: "epoch", Expires: time.Now().Add(time.Hour).UnixMilli()})
				return
			}
			if r.Header.Get("Authorization") == "Bearer router-token" {
				w.Write([]byte(`{"unread_count":1,"first_unread":1,"latest_cursor":1,"item_unread":true}`))
				return
			}
			reads++
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer member-token" || r.URL.Query().Get("view") != "summary" {
				t.Error("unexpected member read")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"unread_count":1,"first_unread":3,"latest_cursor":3}`))
		}))}
		host := &mailboxHost{}

		handler := &service{Config: Config{
			Store: db, Client: client,
			Runtime: queue,
			Retry:   func() { t.Error("unexpected retry") },
		}}
		openInbox(t, handler, team.Config{Client: client, Store: db, Host: host, Mode: "real", Home: t.TempDir()})
		if err := db.Transaction(func(tx *store.Tx) error {
			if err := tx.Save(store.Router, "space", model.Execution{ID: "space", Space: "space", State: "running", Spec: model.Spec{Session: "router-session", Claim: "claim"}}); err != nil {
				return err
			}
			if err := tx.Save(store.Sessions, "cooperative:"+queue.session, map[string]any{
				"worker_id": "external", "space_id": "space", "session_id": queue.session, "membership_epoch": 2,
				"attach_mode": "cooperative", "state": "attached",
			}); err != nil {
				return err
			}
			return tx.Save(store.Worker, "worker", model.Worker{ID: "worker", Space: "space", Session: "worker-session", State: "attached"})
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.SavePage(store.Scan{Epoch: "epoch"}, nil, nil); err != nil {
			t.Fatal(err)
		}
		for _, after := range []int64{0, 3} {
			batch := model.EventBatch{Epoch: "epoch", After: &after, Checkpoint: after + 3, Items: []json.RawMessage{
				routerEvent,
				json.RawMessage(`{"cursor":2,"daemon_id":"daemon","space_id":"space","work_id":"answer","kind":"reply","target_role":"worker","worker_id":"worker","text":"This one."}`),
				json.RawMessage(`{"cursor":3,"daemon_id":"daemon","space_id":"space","work_id":"inbox_3","kind":"cooperative_inbox","inbox_worker_id":"external","membership_epoch":2}`),
			}}
			if err := handler.ReceiveEvents(t.Context(), batch); err != nil {
				t.Fatal(err)
			}
			handler.WaitForDeliveries()
			synctest.Wait()
		}
		if reads != 1 || len(queue.messages) != 1 || !strings.Contains(queue.messages[0], "1 unread. Read with connie inbox --session "+queue.session+".") {
			t.Fatalf("member reads=%d queued=%v", reads, queue.messages)
		}
		bySession := make(map[string]model.Spec)
		for _, input := range host.inputs {
			bySession[input.Session] = input
		}
		if got := bySession["router-session"].ReplyMessageID; got != replyID {
			t.Fatalf("Router reply bound to %q, want %q", got, replyID)
		}
		if len(host.inputs) != 2 || bySession["router-session"].InboxItem != "ask" || bySession["worker-session"].Work != "answer" {
			t.Fatalf("wrong recipient or duplicate delivery: %+v", host.inputs)
		}
		if rows, err := db.Rows(store.Inbox); err != nil || len(rows) != 3 {
			t.Fatalf("inbox records: %d, %v", len(rows), err)
		}
		if rows, err := db.PendingInbox(); err != nil || len(rows) != 0 {
			t.Fatalf("pending records: %d, %v", len(rows), err)
		}
	})
}

func TestDeliveryClearsOnlyScheduledNotices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := service{Config: Config{
			Client: &auth.Client{ID: "daemon"}, Store: daemontest.Store(t),
			Runtime: runtime.Local(),
			Retry:   func() { t.Error("unexpected retry") },
		}}
		first := model.Event{ID: "first", Kind: team.CooperativeNotice, Daemon: s.Client.ID, Space: "space", InboxWorker: "worker", InboxEpoch: 2}
		later := first
		later.ID = "later"
		if err := s.Store.Transaction(func(tx *store.Tx) error {
			if err := tx.Save(store.Inbox, first.ID, first); err != nil {
				return err
			}
			return tx.Save(store.Inbox, later.ID, later)
		}); err != nil {
			t.Fatal(err)
		}
		// The membership is obsolete. A newer notice is outside this batch.
		openInbox(t, &s, team.Config{Client: s.Client, Store: s.Store})
		submitEntry(t, &s, team.Entry{Event: first})
		if rows, err := s.Store.PendingInbox(); err != nil || len(rows) != 1 || rows[0].ID != later.ID {
			t.Fatalf("pending notices: %v, %v", rows, err)
		}
	})
}
