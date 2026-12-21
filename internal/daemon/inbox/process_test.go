package inbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
)

type submittedBatches []team.Events

func (b *submittedBatches) HandleInboxEvents(ctx context.Context, events team.Events) error {
	*b = append(*b, events)
	return nil
}

func TestReconcileDurablePrefixAndVerifiedDetail(t *testing.T) {
	db := daemontest.Store(t)
	large := []byte(fmt.Sprintf(`{"space_id":"s","daemon_id":"daemon-a","work_id":"item-b","text":"%s"}`, strings.Repeat("a", 300*1024)))
	chunks := [][]byte{large[:96*1024], large[96*1024 : 192*1024], large[192*1024 : 288*1024], large[288*1024:]}
	broken := true
	api := daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("cursor")
		switch cursor {
		case "":
			if r.URL.Query().Get("after") != "0" {
				t.Errorf("scan resumed beyond completed checkpoint: %v", r.URL)
			}
			json.NewEncoder(w).Encode(object{"server_epoch": "e", "items": []object{{"space_id": "s", "daemon_id": "daemon-a", "work_id": "item-a"}}, "claims": []object{},
				"has_more": true, "scan_complete": false, "next_page_cursor": "next", "checkpoint_after": 0, "next_cursor": 0})
		case "next":
			if broken {
				w.WriteHeader(503)
				json.NewEncoder(w).Encode(object{"code": "unavailable"})
				return
			}
			json.NewEncoder(w).Encode(object{"server_epoch": "e", "items": []object{{"work_id": "item-b", "detail_cursor": "chunk-0"}}, "claims": []object{},
				"has_more": false, "scan_complete": true, "next_page_cursor": nil, "checkpoint_after": 10, "next_cursor": 10})
		default:
			var n int
			if _, err := fmt.Sscanf(cursor, "chunk-%d", &n); err != nil || n < 0 || n >= len(chunks) {
				t.Errorf("invalid cursor %q", cursor)
				w.WriteHeader(400)
				return
			}
			next := ""
			if n+1 < len(chunks) {
				next = fmt.Sprintf("chunk-%d", n+1)
			}
			json.NewEncoder(w).Encode(object{"server_epoch": "e", "length": len(large), "digest": auth.Digest(large), "chunk": base64.StdEncoding.EncodeToString(chunks[n]), "next_page_cursor": next})
		}
	}))
	var batches submittedBatches
	handler := New(Config{
		Client: &auth.Client{HTTP: api, ID: "daemon-a"}, Store: db,
		HandleInboxEvents: batches.HandleInboxEvents,
		ObserveEpoch: func(epoch string) {
			if epoch != "e" {
				t.Errorf("unexpected epoch: %q", epoch)
			}
		},
	})
	if err := handler.SyncEvents(t.Context()); err == nil || len(batches) != 0 {
		t.Fatal("accepted partial snapshot")
	}
	scan, err := db.Scan()
	if err != nil || scan.Checkpoint != 0 || scan.Page != "next" {
		t.Fatalf("partial scan = %+v, %v", scan, err)
	}
	items, err := db.Rows(store.Inbox)
	if err != nil || len(items) != 1 || items[0].ID != "item-a" {
		t.Fatalf("first page wasn't staged: %v, %v", items, err)
	}
	broken = false
	if err := handler.SyncEvents(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || batches[0].Snapshot == nil || batches[0].Snapshot.Epoch != "e" ||
		len(batches[0].Snapshot.Claims) != 0 || len(batches[0].Projects["s"]) != 2 {
		t.Fatal("expected one batch with both pages and a complete empty inventory")
	}
	scan, err = db.Scan()
	if err != nil || scan.Checkpoint != 10 || scan.Page != "" {
		t.Fatalf("final scan = %+v, %v", scan, err)
	}
	items, err = db.Rows(store.Inbox)
	if err != nil || len(items) != 2 || string(items[1].JSON) != string(large) {
		t.Fatalf("verified detail missing: %d rows, %v", len(items), err)
	}
}

func TestPushAndRetrySubmitPendingEventsWithoutSnapshot(t *testing.T) {
	db := daemontest.Store(t)
	after := int64(10)
	if err := db.SavePage(store.Scan{Epoch: "e", Checkpoint: after}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var batches submittedBatches
	d := New(Config{HandleInboxEvents: batches.HandleInboxEvents,
		Client: &auth.Client{HTTP: daemontest.HTTP(http.NotFoundHandler()), ID: "daemon-a"}, Store: db,
	})
	push := model.EventBatch{After: &after, Epoch: "e", Checkpoint: 11, Items: []json.RawMessage{
		json.RawMessage(`{"space_id":"s","daemon_id":"daemon-a","work_id":"message","kind":"message","target_role":"router","cursor":11}`),
	}}
	if err := d.ReceiveEvents(t.Context(), push); err != nil {
		t.Fatal(err)
	}
	if err := d.RetryPendingEvents(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 2 {
		t.Fatalf("got %d submissions, want push and retry", len(batches))
	}
	for _, batch := range batches {
		entries := batch.Projects["s"]
		if batch.Snapshot != nil || len(entries) != 1 || entries[0].ID != "message" || entries[0].TargetRole != "router" {
			t.Fatal("push and retry must route the same durable message without an inventory")
		}
	}
}

func TestReconcileCatchesUpExistingCooperativeMembershipOnce(t *testing.T) {
	db := daemontest.Store(t)
	if err := db.Transaction(func(tx *store.Tx) error {
		return tx.Save(store.Sessions, "cooperative:cs_previous", object{
			"worker_id": "member", "session_id": "cs_previous", "space_id": "project",
			"membership_epoch": 2, "state": "attached", "attach_mode": "cooperative",
		})
	}); err != nil {
		t.Fatal(err)
	}
	api := daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") != "12" {
			t.Errorf("unexpected restart cursor: %s", r.URL)
		}
		json.NewEncoder(w).Encode(object{"server_epoch": "v2", "items": []object{}, "claims": []object{},
			"checkpoint_after": 12, "next_cursor": 12, "scan_complete": true, "cooperative_notices": true})
	}))
	var batches submittedBatches
	receiver := New(Config{
		Client: &auth.Client{HTTP: api, ID: "daemon-a"}, Store: db,
		HandleInboxEvents: batches.HandleInboxEvents, ObserveEpoch: func(epoch string) {},
	})
	if err := db.SavePage(store.Scan{Checkpoint: 12}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := receiver.SyncEvents(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Rows(store.Inbox)
	if err != nil || len(rows) != 1 {
		t.Fatalf("missing catch-up notice: %v, %v", rows, err)
	}
	var item model.Event
	if json.Unmarshal(rows[0].JSON, &item) != nil || item.Kind != team.CooperativeNotice || item.InboxWorker != "member" ||
		item.InboxEpoch != 2 || item.Cursor != 0 || item.Space != "project" || item.Daemon != "daemon-a" {
		t.Fatal("wrong catch-up identity")
	}
	if err := db.Transaction(func(tx *store.Tx) error { return tx.Remove(store.Inbox, item.ID) }); err != nil {
		t.Fatal(err)
	}
	scan, err := db.Scan()
	if err != nil || !scan.CooperativeNotices {
		t.Fatal("migration not persisted", err)
	}
	if err := receiver.SyncEvents(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows, err := db.Rows(store.Inbox); err != nil || len(rows) != 0 {
		t.Fatal("idle scan requeued old membership", err)
	}
}
