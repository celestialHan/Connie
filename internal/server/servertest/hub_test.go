package servertest

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/protocol/devicerpc"
	"connie/internal/server/dal"

	"github.com/gorilla/websocket"
)

func startDaemonTestServer(t *testing.T, app *API, timeout time.Duration) (*http.Server, Listener) {
	t.Helper()
	listener := NewListener()
	server := &http.Server{Handler: app, ReadTimeout: timeout, WriteTimeout: timeout}
	server.RegisterOnShutdown(app.Push.Shutdown)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
		app.Push.Shutdown()
	})
	return server, listener
}

func TestCollabDaemonConnect(t *testing.T) {
	l := newCollabL1(t)
	httpServer, listener := startDaemonTestServer(t, l.app, time.Second)

	const path = "/daemons/daemon-a/connect"
	DialDaemon(t, listener, "", path+"?token=daemon-a", nil, 403)
	DialDaemon(t, listener, "daemon-a", path+"?token=daemon-a", nil, 400)
	DialDaemon(t, listener, "daemon-a", path+"?", nil, 400)
	DialDaemon(t, listener, "daemon-b", path, nil, 403)
	DialDaemon(t, listener, "user-a", path, nil, 403)
	DialDaemon(t, listener, "daemon-a", path, http.Header{"Sec-Websocket-Protocol": {"synthetic-secret"}}, 400)
	DialDaemon(t, listener, "daemon-a", path, http.Header{"Origin": {"https://external.example"}}, 400)
	l.call("GET", path, "daemon-a", nil, 400)
	l.call("POST", path, "daemon-a", Object{"request_id": "bad-method"}, 405)

	first := DialDaemon(t, listener, "daemon-a", path, nil, 101)
	second := DialDaemon(t, listener, "daemon-peer", path, nil, 101)
	ExpectClose(t, first, 4002, "daemon_replaced")
	other := DialDaemon(t, listener, "daemon-b", "/daemons/daemon-b/connect", nil, 101)
	// Wait beyond the HTTP deadlines, then prove the upgraded peer can still exchange control frames.
	time.Sleep(1100 * time.Millisecond)
	pong := make(chan struct{}, 1)
	second.SetPongHandler(func(data string) error {
		if data == "keepalive" {
			pong <- struct{}{}
		}
		return nil
	})
	if err := second.WriteControl(websocket.PingMessage, []byte("keepalive"), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	disconnected := make(chan error, 1)
	go func() {
		_, _, err := second.ReadMessage()
		disconnected <- err
	}()
	select {
	case <-pong:
	case err := <-disconnected:
		t.Fatalf("expected pong after HTTP deadline, got %v", err)
	}
	third := DialDaemon(t, listener, "daemon-a", path, nil, 101)
	CheckClose(t, <-disconnected, 4002, "daemon_replaced")
	if err := httpServer.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	ExpectClose(t, third, 4005, "service_shutdown")
	ExpectClose(t, other, 4005, "service_shutdown")
}

func TestCollabDaemonConnectExpires(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	var clock atomic.Int64
	clock.Store(l.now.UnixMilli())
	l.opts.Now = func() time.Time { return time.UnixMilli(clock.Load()) }
	l.registry[rules.Digest([]byte("daemon-b"))]["expires_at"] = json.Number(strconv.FormatInt(l.opts.Now().Add(-time.Second).UnixMilli(), 10))
	expiry := l.opts.Now().Add(time.Second)
	l.registry[rules.Digest([]byte("daemon-a"))]["expires_at"] = json.Number(strconv.FormatInt(expiry.UnixMilli(), 10))
	l.reopen()
	_, listener := startDaemonTestServer(t, l.app, time.Second)
	DialDaemon(t, listener, "daemon-b", "/daemons/daemon-b/connect", nil, 403)
	const path = "/daemons/daemon-a/connect"
	conn := DialDaemon(t, listener, "daemon-a", path, nil, 101)
	ExpectClose(t, conn, 4004, "credential_expired")
	clock.Add(time.Minute.Milliseconds())
	rows := jsonx.List(l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200), "workers")
	if len(rows) != 1 || rows[0].(Object)["activity_state"] != "offline" || jsonx.Has(rows[0].(Object), "activity_reason") {
		t.Fatal(rows)
	}
	DialDaemon(t, listener, "daemon-a", path, nil, 403)
}

func TestWorkbenchWorkerPresence(t *testing.T) {
	l := newCollabL1(t)
	var clock atomic.Int64
	clock.Store(l.now.UnixMilli())
	l.opts.Now = func() time.Time { return time.UnixMilli(clock.Load()) }
	l.reopen()
	l.setup()

	// Seed the other attachment states without involving host execution.
	active := []string{l.workerID, "coop-detaching", "controlled-attached", "controlled-detaching"}
	inactive := []string{"detached", "unknown", "no-daemon", "other-daemon"}
	tx, err := l.storage.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, row := range []struct{ id, daemon, mode, state string }{
		{"coop-detaching", "daemon-a", "cooperative", "detaching"},
		{"controlled-attached", "daemon-a", "controlled", "attached"},
		{"controlled-detaching", "daemon-a", "controlled", "detaching"},
		{"detached", "daemon-a", "controlled", "detached"},
		{"unknown", "daemon-a", "cooperative", "unknown"},
		{"no-daemon", "", "cooperative", "attached"},
		{"other-daemon", "daemon-b", "cooperative", "attached"},
	} {
		worker := Object{"worker_id": row.id, "space_id": l.space[len("/spaces/"):], "tool": "codex",
			"attach_mode": row.mode, "state": row.state}
		if row.daemon != "" {
			worker["daemon_id"] = row.daemon
		}
		if err := dal.CollabSave(tx, dal.Workers, row.id, worker); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	check := func(state, reason string) {
		t.Helper()
		overview := l.call("GET", "/workbench"+l.space, "user-a", nil, 200)
		if overview["router_activity_state"] != state {
			t.Fatalf("router presence: want %s, got %v", state, overview["router_activity_state"])
		}
		rows := jsonx.List(l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200), "workers")
		if len(rows) != len(active)+len(inactive) {
			t.Fatalf("member rows changed: %v", rows)
		}
		byID := make(map[string]Object, len(rows))
		for _, row := range rows {
			worker := row.(Object)
			if jsonx.Has(worker, "daemon_id") {
				t.Fatalf("internal daemon ID in projection: %v", worker)
			}
			byID[jsonx.Str(worker, "worker_id")] = worker
		}
		for _, ids := range [][]string{active, inactive} {
			for _, id := range ids {
				wantState, wantReason := state, reason
				if slices.Contains(inactive, id) {
					wantState, wantReason = "offline", ""
				}
				worker := byID[id]
				if worker["activity_state"] != wantState || jsonx.Str(worker, "activity_reason") != wantReason ||
					jsonx.Has(worker, "activity_reason") != (wantReason != "") {
					t.Fatalf("worker %s: expected %s / %q, got %v", id, wantState, wantReason, worker)
				}
			}
		}
	}

	_, listener := startDaemonTestServer(t, l.app, time.Second)
	const path = "/daemons/daemon-a/connect"
	check("offline", "")
	DialDaemon(t, listener, "daemon-b", path, nil, 403)
	clock.Add(time.Minute.Milliseconds())
	check("offline", "")

	connect := func(secret string) *websocket.Conn {
		t.Helper()
		conn := DialDaemon(t, listener, secret, path, nil, 101)
		waitDaemonActivity(t, l.app, "online")
		return conn
	}
	drop := func(conn *websocket.Conn) {
		t.Helper()
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
		waitDaemonActivity(t, l.app, "offline")
	}
	first := connect("daemon-a")
	check("online", "")
	second := connect("daemon-peer")
	ExpectClose(t, first, 4002, "daemon_replaced")
	check("online", "")

	drop(second)
	check("offline", "")
	clock.Add((30*time.Second - time.Millisecond).Milliseconds())
	check("offline", "")
	third := connect("daemon-a")
	check("online", "")

	drop(third)
	check("offline", "")
	clock.Add((30 * time.Second).Milliseconds())
	check("offline", "daemon_unreachable")
	fourth := connect("daemon-a")
	check("online", "")

	shutdown := make(chan struct{})
	go func() {
		l.app.Push.Shutdown()
		close(shutdown)
	}()
	ExpectClose(t, fourth, 4005, "service_shutdown")
	<-shutdown
	clock.Add(time.Minute.Milliseconds())
	check("offline", "")
}

func waitDaemonActivity(t *testing.T, app *API, want string) {
	t.Helper()
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		if state, _ := app.Push.Activity("daemon-a"); state == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("daemon-a did not become %s", want)
}

func TestIntegrationCommittedEventWakesLegacyDaemon(t *testing.T) {
	l := newCollabL1(t)
	_, listener := startDaemonTestServer(t, l.app, time.Second)
	conn := DialDaemon(t, listener, "daemon-a", "/daemons/daemon-a/connect", http.Header{devicerpc.EventProtocolHeader: {devicerpc.LegacyEventPing}}, 101)
	waitDaemonActivity(t, l.app, "online")
	got := make(chan string, 1)
	conn.SetPingHandler(func(payload string) error { got <- payload; return nil })
	go func() { _, _, _ = conn.ReadMessage() }()
	if err := l.transact(t.Context(), func(tx *sql.Tx) error {
		_, err := dal.AppendEvent(tx, "notice:work", "message", "space", 1, Object{"daemon_id": "daemon-a", "text": "private"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case payload := <-got:
		if payload != devicerpc.LegacyEventPing {
			t.Fatalf("unexpected work ping: %q", payload)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing wakeup")
	}
}

func TestEventHintOnlyForCommittedTarget(t *testing.T) {
	l := newCollabL1(t)
	target, other := 0, 0
	wake := func(id string) {
		switch id {
		case "daemon-a":
			target++
		case "daemon-b":
			other++
		default:
			t.Errorf("unexpected target %s", id)
		}
	}
	rollback := errors.New("rollback")
	write := func(failure error) error {
		return dal.TransactEvents(t.Context(), l.storage, func(tx *sql.Tx) error {
			if err := dal.CollabSave(tx, dal.Spawns, "spawn", Object{"daemon_id": "daemon-a", "state": "approved"}); err != nil {
				return err
			}
			if target != 0 {
				t.Error("hint sent before commit")
			}
			return failure
		}, wake, func(stage string) { t.Log(stage) })
	}
	if err := write(rollback); !errors.Is(err, rollback) || target != 0 {
		t.Fatal("rollback published event", err)
	}
	if err := write(nil); err != nil || target != 1 || other != 0 {
		t.Fatal("incorrect target", err)
	}
}

func TestIntegrationDaemonReceivesCommittedEvents(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	page := l.call("GET", "/daemons/daemon-a/work?after=0", "daemon-a", nil, 200)
	after := jsonx.Num(page, "checkpoint_after")
	_, listener := startDaemonTestServer(t, l.app, time.Second)
	conn := DialDaemon(t, listener, "daemon-a", "/daemons/daemon-a/connect", http.Header{
		devicerpc.EventProtocolHeader: {devicerpc.LegacyEventPing},
		devicerpc.EventAfterHeader:    {strconv.FormatInt(after, 10)},
	}, 101)
	waitDaemonActivity(t, l.app, "online")
	for _, text := range []string{"first", "second"} {
		message := l.write("/workbench"+l.space+"/messages", "user-a", "push-"+text, Object{"text": text}, 202)
		kind, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		var req devicerpc.Request
		if kind != websocket.TextMessage || json.Unmarshal(raw, &req) != nil || req.Method != "events" {
			t.Fatalf("unexpected event envelope %s", raw)
		}
		batch, err := dal.CollabObject(req.Events)
		if err != nil || jsonx.Num(batch, "after") != after || jsonx.Num(batch, "checkpoint_after") <= after || batch["server_epoch"] != page["server_epoch"] {
			t.Fatalf("unexpected range %v: %v", batch, err)
		}
		found := false
		for _, v := range jsonx.List(batch, "items") {
			event, _ := v.(Object)
			if event["daemon_id"] != "daemon-a" || jsonx.Num(event, "cursor") > jsonx.Num(batch, "checkpoint_after") {
				t.Fatal("event outside authorized range")
			}
			if event["message_id"] == message["message_id"] && event["kind"] == "message" && event["text"] == text && jsonx.Num(event, "cursor") > after {
				found = true
			}
		}
		if !found {
			t.Fatal("committed message missing from event stream")
		}
		after = jsonx.Num(batch, "checkpoint_after")
	}
}

func TestIntegrationProjectFinishReachesOnlyRouterController(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	const work = "/daemons/daemon-a/work?after="
	after := jsonx.Num(l.call("GET", work+"0", "daemon-a", nil, 200), "checkpoint_after")
	cursor := strconv.FormatInt(after, 10)
	_, listener := startDaemonTestServer(t, l.app, time.Second)
	conn := DialDaemon(t, listener, "daemon-a", "/daemons/daemon-a/connect", http.Header{
		devicerpc.EventProtocolHeader: {devicerpc.LegacyEventPing},
		devicerpc.EventAfterHeader:    {cursor},
	}, 101)
	waitDaemonActivity(t, l.app, "online")
	finished := l.write(l.space+"/finish", l.router, "finish", Object{"summary": "done"}, 200)
	var req devicerpc.Request
	if err := conn.ReadJSON(&req); err != nil || req.Method != "events" {
		t.Fatalf("expected finish push, got %s, %v", req.Method, err)
	}
	batch, err := dal.CollabObject(req.Events)
	if err != nil || jsonx.Num(batch, "after") != after {
		t.Fatalf("unexpected finish range: %v, %v", batch, err)
	}
	items := jsonx.List(batch, "items")
	if len(items) != 1 {
		t.Fatalf("expected one finish event, got %v", items)
	}
	event := items[0].(Object)
	if event["kind"] != "project_finished" || event["space_id"] != finished["space_id"] ||
		event["claim_id"] != l.wakeClaim || event["session_id"] != "router-session" ||
		jsonx.Str(event, "work_id") == "" || jsonx.Has(event, "summary") || jsonx.Has(event, "controller_grant") {
		t.Fatalf("unexpected finish event: %v", event)
	}
	replay := l.call("GET", work+cursor, "daemon-a", nil, 200)
	if !protocol.EqualJSON(items, jsonx.List(replay, "items")) || len(jsonx.List(replay, "claims")) != 0 {
		t.Fatal("catch-up must return the same event and no active Router claim")
	}
	peer := l.call("GET", work+cursor, "daemon-peer", nil, 200)
	if len(jsonx.List(peer, "items")) != 0 {
		t.Fatal("another controller received the finish event")
	}
	log := l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200)
	for _, raw := range jsonx.List(log, "items") {
		if raw.(Object)["kind"] == "project_finished" {
			t.Fatal("internal finish event appeared in the workbench")
		}
	}
}
