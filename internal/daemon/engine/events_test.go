package engine

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/dispatcher"
	"connie/internal/daemon/inbox"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/serverapi"
)

func newEventEngine(t *testing.T, client *auth.Client, db *store.Store, cfg team.Config) *Engine {
	t.Helper()
	svc, shutdown := team.New(cfg)
	t.Cleanup(shutdown)
	d := &Engine{logger: slog.Default()}
	d.initEvents()
	d.Inbox = inbox.New(inbox.Config{
		Client: client, Store: db, ObserveEpoch: func(epoch string) {},
		HandleInboxEvents: svc.HandleInboxEvents, Logger: d.logger, Retry: d.retryEvents,
	})
	d.Dispatcher = &dispatcher.Dispatcher{Inbox: d.Inbox}
	return d
}

func TestSyncCoalescesHintsAndFallsBackOnDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); synctest.Wait() }()
		api := daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer token" {
				t.Error("unauthenticated event read")
			}
			json.NewEncoder(w).Encode(object{"server_epoch": "e", "scan_complete": true, "claims": []object{}, "items": []object{}})
		}))
		d := newEventEngine(t, &auth.Client{HTTP: api, ID: "daemon", Token: "token"}, daemontest.Store(t), team.Config{})
		push := true
		blocked := make(chan struct{})
		reads := 0
		go d.runEvents(ctx, func() bool { return push }, func() {
			reads++
			if reads == 1 {
				<-blocked
			}
		})
		synctest.Wait()
		for range 30 {
			d.Resync()
		}
		close(blocked)
		synctest.Wait()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if reads != 2 {
			t.Fatalf("unexpected reads while connected: %d", reads)
		}
		time.Sleep(20 * time.Second)
		synctest.Wait()
		if reads != 2 {
			t.Fatal("connected feed triggered an idle HTTP scan")
		}
		push = false
		d.Resync()
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if reads != 4 {
			t.Fatalf("missing disconnect recovery: %d reads", reads)
		}
	})
}

func TestEventsRetryPartialSnapshotBeforeReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); synctest.Wait() }()
		var attempts, ready atomic.Int32
		api := daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			page := object{"server_epoch": "e", "items": []object{}, "claims": []object{}}
			switch r.URL.Query().Get("cursor") {
			case "":
				attempts.Add(1)
				if r.URL.Query().Get("after") != "0" {
					t.Error("resumed from a partial snapshot")
				}
				page["has_more"], page["next_page_cursor"] = true, "second"
			case "second":
				if attempts.Load() == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				page["scan_complete"], page["checkpoint_after"], page["next_cursor"] = true, 7, 7
			default:
				t.Error("unexpected page cursor")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			json.NewEncoder(w).Encode(page)
		}))
		d := newEventEngine(t, &auth.Client{HTTP: api, ID: "daemon", Token: "token"}, daemontest.Store(t), team.Config{})
		go d.runEvents(ctx, func() bool { return true }, func() { ready.Add(1) })
		synctest.Wait()
		if cursor, err := d.Inbox.GetCheckpoint(); err != nil || cursor != 0 || ready.Load() != 0 || attempts.Load() != 1 {
			t.Fatalf("partial snapshot: cursor=%d ready=%d attempts=%d err=%v", cursor, ready.Load(), attempts.Load(), err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if cursor, err := d.Inbox.GetCheckpoint(); err != nil || cursor != 7 || ready.Load() != 1 || attempts.Load() != 2 {
			t.Fatalf("retried snapshot: cursor=%d ready=%d attempts=%d err=%v", cursor, ready.Load(), attempts.Load(), err)
		}
	})
}

func TestEventGapReconcilesAndLiveWakeRunsAfterCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); synctest.Wait() }()
		db := daemontest.Store(t)
		reads, wakes := 0, 0
		api := daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case serverapi.Route("claims"):
				wakes++
				var claim object
				if err := json.NewDecoder(r.Body).Decode(&claim); err != nil || claim["work_id"] != "w" {
					t.Error("unexpected wake claim")
				}
				scan, err := db.Scan()
				if err != nil || scan.Checkpoint != 7 {
					t.Error("checkpoint missing before wake")
				}
				rows, err := db.PendingInbox()
				if err != nil || len(rows) != 1 || rows[0].ID != "w" {
					t.Error("event missing before wake")
				}
				json.NewEncoder(w).Encode(object{"kind": "wake", "work_id": "w", "daemon_id": "daemon", "space_id": "space", "claim_id": "claim", "state": "claimed"})
			case serverapi.Route("tokens"):
				json.NewEncoder(w).Encode(auth.Credential{Token: "router-token", Expires: time.Now().Add(time.Hour).UnixMilli()})
			default:
				reads++
				if r.URL.Query().Get("after") != "0" {
					t.Error("gap advanced the checkpoint")
				}
				json.NewEncoder(w).Encode(object{"server_epoch": "e", "scan_complete": true, "claims": []object{}, "items": []object{}})
			}
		}))
		client := &auth.Client{HTTP: api, ID: "daemon", Token: "token"}
		host := team.NewHost(ctx, team.HostConfig{Mock: true})
		defer host.Close()
		d := newEventEngine(t, client, db, team.Config{Client: client, Store: db, Host: host.GetHost(), Mode: host.Mode()})
		go d.runEvents(ctx, func() bool { return true }, func() {})
		synctest.Wait()
		d.receiveEvents(json.RawMessage(`{"after":4,"checkpoint_after":5,"server_epoch":"e","items":[]}`))
		synctest.Wait()
		if reads != 2 {
			t.Fatalf("expected initial and gap reads, got %d", reads)
		}
		d.receiveEvents(json.RawMessage(`{"after":0,"checkpoint_after":7,"server_epoch":"e","items":[{"cursor":7,"work_id":"w","daemon_id":"daemon","space_id":"space","kind":"wake"}]}`))
		synctest.Wait()
		if reads != 2 || wakes != 1 {
			t.Fatalf("unexpected HTTP reads %d or wakes %d", reads, wakes)
		}
		if row, found, err := db.GetExecution(store.Router, "space"); err != nil || !found || row.Claim != "claim" || row.State != "running" || row.CredentialPending {
			t.Fatalf("Router did not start after wake: %v", err)
		}
	})
}
