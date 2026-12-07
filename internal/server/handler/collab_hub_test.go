package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service"
	"github.com/gorilla/websocket"
)

// Use an in-process listener so the HTTP upgrade can run in offline sandboxes.
type daemonTestListener struct {
	incoming chan net.Conn
	done     chan struct{}
}

func (l daemonTestListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.incoming:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l daemonTestListener) Close() error {
	close(l.done)
	return nil
}

func (l daemonTestListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func (l daemonTestListener) dial(ctx context.Context, network, address string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.incoming <- server:
		return client, nil
	case <-ctx.Done():
		_ = client.Close()
		_ = server.Close()
		return nil, ctx.Err()
	}
}

func startDaemonTestServer(t *testing.T, app *Server, timeout time.Duration) (*http.Server, daemonTestListener) {
	t.Helper()
	listener := daemonTestListener{incoming: make(chan net.Conn), done: make(chan struct{})}
	server := &http.Server{Handler: app, ReadTimeout: timeout, WriteTimeout: timeout}
	server.RegisterOnShutdown(app.CloseDaemonConnections)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
		app.CloseDaemonConnections()
	})
	return server, listener
}

func dialDaemonTest(t *testing.T, listener daemonTestListener, secret, path string, headers http.Header, status int) *websocket.Conn {
	t.Helper()
	if headers == nil {
		headers = make(http.Header)
	}
	if secret != "" {
		headers.Set("Authorization", "Bearer "+secret)
	}
	dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second, NetDialContext: listener.dial}
	conn, response, err := dialer.DialContext(t.Context(), "ws://127.0.0.1"+collabURL+path, headers)
	if conn != nil {
		t.Cleanup(func() { _ = conn.Close() })
	}
	if response == nil {
		t.Fatalf("expected HTTP %d, received %v", status, err)
	}
	defer response.Body.Close()
	if response.StatusCode != status || (err == nil) != (status == 101) || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("expected HTTP %d, received HTTP %d (%v)", status, response.StatusCode, err)
	}
	if conn == nil {
		return nil
	}
	if epoch := response.Header.Get("X-Connie-Server-Epoch"); epoch == "" {
		t.Fatal("missing server epoch on upgrade")
	}
	if err := conn.SetReadDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func expectDaemonClose(t *testing.T, conn *websocket.Conn, code int, reason string) {
	t.Helper()
	_, _, err := conn.ReadMessage()
	checkDaemonClose(t, err, code, reason)
}

func checkDaemonClose(t *testing.T, err error, code int, reason string) {
	t.Helper()
	var closed *websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != code || closed.Text != reason {
		t.Fatalf("expected close %d %s, got %v", code, reason, err)
	}
}

func TestCollabDaemonConnect(t *testing.T) {
	l := newCollabL1(t)
	httpServer, listener := startDaemonTestServer(t, l.app, time.Second)

	const path = "/daemons/daemon-a/connect"
	dialDaemonTest(t, listener, "", path+"?token=daemon-a", nil, 403)
	dialDaemonTest(t, listener, "daemon-a", path+"?token=daemon-a", nil, 400)
	dialDaemonTest(t, listener, "daemon-a", path+"?", nil, 400)
	dialDaemonTest(t, listener, "daemon-b", path, nil, 403)
	dialDaemonTest(t, listener, "user-a", path, nil, 403)
	dialDaemonTest(t, listener, "daemon-a", path, http.Header{"Cookie": {observerCookie + "=sample"}}, 403)
	dialDaemonTest(t, listener, "daemon-a", path, http.Header{"Sec-Websocket-Protocol": {"synthetic-secret"}}, 400)
	dialDaemonTest(t, listener, "daemon-a", path, http.Header{"Origin": {"https://external.example"}}, 400)
	l.call("GET", path, "daemon-a", nil, 400)
	l.call("POST", path, "daemon-a", Object{"request_id": "bad-method"}, 405)

	first := dialDaemonTest(t, listener, "daemon-a", path, nil, 101)
	second := dialDaemonTest(t, listener, "daemon-peer", path, nil, 101)
	expectDaemonClose(t, first, 4002, "daemon_replaced")
	other := dialDaemonTest(t, listener, "daemon-b", "/daemons/daemon-b/connect", nil, 101)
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
	third := dialDaemonTest(t, listener, "daemon-a", path, nil, 101)
	checkDaemonClose(t, <-disconnected, 4002, "daemon_replaced")
	if err := httpServer.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectDaemonClose(t, third, 4005, "service_shutdown")
	expectDaemonClose(t, other, 4005, "service_shutdown")
}

func TestCollabDaemonConnectExpires(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	var clock atomic.Int64
	clock.Store(l.now.UnixMilli())
	l.opts.Now = func() time.Time { return time.UnixMilli(clock.Load()) }
	l.config.collab[service.Digest([]byte("daemon-b"))]["expires_at"] = json.Number(strconv.FormatInt(l.opts.Now().Add(-time.Second).UnixMilli(), 10))
	expiry := l.opts.Now().Add(time.Second)
	l.config.collab[service.Digest([]byte("daemon-a"))]["expires_at"] = json.Number(strconv.FormatInt(expiry.UnixMilli(), 10))
	l.reopen()
	_, listener := startDaemonTestServer(t, l.app, time.Second)
	dialDaemonTest(t, listener, "daemon-b", "/daemons/daemon-b/connect", nil, 403)
	const path = "/daemons/daemon-a/connect"
	conn := dialDaemonTest(t, listener, "daemon-a", path, nil, 101)
	expectDaemonClose(t, conn, 4004, "credential_expired")
	clock.Add(time.Minute.Milliseconds())
	rows := wirejson.List(l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200), "workers")
	if len(rows) != 1 || rows[0].(Object)["activity_state"] != "offline" || wirejson.Has(rows[0].(Object), "activity_reason") {
		t.Fatal(rows)
	}
	dialDaemonTest(t, listener, "daemon-a", path, nil, 403)
}

func TestHubRejectsLateHandshakeAfterDisconnect(t *testing.T) {
	var hub collabHub
	listener := daemonTestListener{incoming: make(chan net.Conn), done: make(chan struct{})}
	upgraded := make(chan *websocket.Conn, 1)
	upgrader := websocket.Upgrader{HandshakeTimeout: daemonWriteTimeout}
	httpServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers := http.Header{"Cache-Control": {"no-store"}, "X-Connie-Server-Epoch": {"test"}}
		conn, err := upgrader.Upgrade(w, r, headers)
		if err != nil {
			t.Error(err)
		}
		upgraded <- conn
	})}
	go func() { _ = httpServer.Serve(listener) }()
	t.Cleanup(func() { _ = httpServer.Close() })
	newPeer := func(order uint64) (*collabPeer, *websocket.Conn) {
		t.Helper()
		client := dialDaemonTest(t, listener, "", "/daemons/daemon-a/connect", nil, 101)
		conn := <-upgraded
		t.Cleanup(func() { _ = conn.Close() })
		return &collabPeer{conn: conn, order: order}, client
	}

	const daemon = "daemon-a"
	lostAt := time.Unix(100, 0)
	clock := lostAt
	now := func() time.Time { return clock }
	checkActivity := func(wantState, wantReason string) {
		t.Helper()
		if state, reason := hub.activity(daemon, now); state != wantState || reason != wantReason {
			t.Fatalf("expected %s / %q, got %s / %q", wantState, wantReason, state, reason)
		}
	}

	early, earlyClient := newPeer(1)
	late, lateClient := newPeer(2)
	first, firstClient := newPeer(3)
	newer, newerClient := newPeer(4)
	if !hub.register(daemon, first) {
		t.Fatal("initial handshake rejected")
	}
	replaced := make(chan bool, 1)
	go func() { replaced <- hub.register(daemon, newer) }()
	expectDaemonClose(t, firstClient, 4002, "daemon_replaced")
	if !<-replaced {
		t.Fatal("newer handshake rejected")
	}
	checkActivity("online", "")

	if err := newerClient.Close(); err != nil {
		t.Fatal(err)
	}
	lost, expired := newer.serve(0, now, nil)
	if !lost || expired {
		t.Fatalf("expected unexpected disconnect, got lost=%v expired=%v", lost, expired)
	}
	hub.remove(daemon, newer, lost, now)
	reject := func(peer *collabPeer, client *websocket.Conn) {
		t.Helper()
		disconnected := make(chan error, 1)
		go func() {
			_, _, err := client.ReadMessage()
			disconnected <- err
		}()
		if hub.register(daemon, peer) {
			t.Fatalf("late handshake %d accepted", peer.order)
		}
		checkDaemonClose(t, <-disconnected, 4002, "daemon_replaced")
		if got := hub.lostAt[daemon]; !got.Equal(lostAt) {
			t.Fatalf("loss time changed to %v, expected %v", got, lostAt)
		}
	}
	clock = lostAt.Add(daemonReconnectWindow - time.Millisecond)
	checkActivity("offline", "")
	reject(early, earlyClient)
	checkActivity("offline", "")

	clock = lostAt.Add(daemonReconnectWindow)
	checkActivity("offline", "daemon_unreachable")
	reject(late, lateClient)
	checkActivity("offline", "daemon_unreachable")
	duplicate, duplicateClient := newPeer(4)
	reject(duplicate, duplicateClient)
	checkActivity("offline", "daemon_unreachable")

	reconnected, reconnectedClient := newPeer(5)
	if !hub.register(daemon, reconnected) {
		t.Fatal("fresh reconnect rejected")
	}
	checkActivity("online", "")
	if _, ok := hub.lostAt[daemon]; ok {
		t.Fatal("reconnect retained loss time")
	}
	shutdown := make(chan struct{})
	go func() {
		hub.CloseAll("service_shutdown")
		close(shutdown)
	}()
	expectDaemonClose(t, reconnectedClient, 4005, "service_shutdown")
	<-shutdown
	checkActivity("offline", "")
	if len(hub.accepted) != 0 {
		t.Fatal("shutdown retained accepted orders")
	}
}

func TestWorkbenchWorkerPresence(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	var clock atomic.Int64
	clock.Store(l.now.UnixMilli())
	l.app.now = func() time.Time { return time.UnixMilli(clock.Load()) }

	// Seed the other attachment states without involving host execution.
	active := []string{l.workerID, "coop-detaching", "controlled-attached", "controlled-detaching"}
	inactive := []string{"detached", "unknown", "no-daemon", "other-daemon"}
	tx, err := l.app.db.Begin()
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
		rows := wirejson.List(l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200), "workers")
		if len(rows) != len(active)+len(inactive) {
			t.Fatalf("member rows changed: %v", rows)
		}
		byID := make(map[string]Object, len(rows))
		for _, row := range rows {
			worker := row.(Object)
			if wirejson.Has(worker, "daemon_id") {
				t.Fatalf("internal daemon ID in projection: %v", worker)
			}
			byID[wirejson.Str(worker, "worker_id")] = worker
		}
		for _, ids := range [][]string{active, inactive} {
			for _, id := range ids {
				wantState, wantReason := state, reason
				if slices.Contains(inactive, id) {
					wantState, wantReason = "offline", ""
				}
				worker := byID[id]
				if worker["activity_state"] != wantState || wirejson.Str(worker, "activity_reason") != wantReason ||
					wirejson.Has(worker, "activity_reason") != (wantReason != "") {
					t.Fatalf("worker %s: expected %s / %q, got %v", id, wantState, wantReason, worker)
				}
			}
		}
	}

	_, listener := startDaemonTestServer(t, l.app, time.Second)
	const path = "/daemons/daemon-a/connect"
	check("offline", "")
	dialDaemonTest(t, listener, "daemon-b", path, nil, 403)
	clock.Add(time.Minute.Milliseconds())
	check("offline", "")

	connect := func(secret string) *websocket.Conn {
		t.Helper()
		conn := dialDaemonTest(t, listener, secret, path, nil, 101)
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
	expectDaemonClose(t, first, 4002, "daemon_replaced")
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
		l.app.CloseDaemonConnections()
		close(shutdown)
	}()
	expectDaemonClose(t, fourth, 4005, "service_shutdown")
	<-shutdown
	clock.Add(time.Minute.Milliseconds())
	check("offline", "")
}

func waitDaemonActivity(t *testing.T, app *Server, want string) {
	t.Helper()
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		if state, _ := app.collabHub.activity("daemon-a", app.now); state == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("daemon-a did not become %s", want)
}

func TestWakeupVersionNegotiation(t *testing.T) {
	for _, scenario := range []struct {
		name, version      string
		enabled, confirmed bool
	}{
		{"old-server-old-daemon", "", false, false},
		{"old-server-new-daemon", "1", false, false},
		{"new-server-old-daemon", "", true, false},
		{"new-server-new-daemon", "1", true, true},
		{"unsupported", "2", true, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			l := newCollabL1(t)
			l.config.wakeup = scenario.enabled
			l.reopen()
			_, listener := startDaemonTestServer(t, l.app, time.Second)
			dialer := websocket.Dialer{NetDialContext: listener.dial}
			headers := http.Header{"Authorization": {"Bearer daemon-a"}}
			if scenario.version != "" {
				headers.Set(wirejson.WakeupVersionHeader, scenario.version)
			}
			conn, reply, err := dialer.DialContext(t.Context(), "ws://localhost"+collabURL+"/daemons/daemon-a/connect", headers)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			defer reply.Body.Close()
			if version := reply.Header.Get(wirejson.WakeupVersionHeader); (version == "1") != scenario.confirmed {
				t.Fatalf("unexpected confirmation %q", version)
			}
		})
	}
}

func TestWakeupHubCoalescesWithoutWaitingForWriter(t *testing.T) {
	hub := &collabHub{peers: map[string]*collabPeer{
		"daemon-a": {wakeup: make(chan struct{}, 1)},
		"daemon-b": {wakeup: make(chan struct{}, 1)},
		"legacy":   {},
	}}
	for daemon := range hub.peers {
		hub.declare(daemon, 1, true)
	}
	for range 100 {
		hub.notify("daemon-a")
	}
	hub.notify("legacy")
	hub.notify("disconnected")
	if len(hub.peers["daemon-a"].wakeup) != 1 || len(hub.peers["daemon-b"].wakeup) != 0 {
		t.Fatal("expected one pending hint, scoped to daemon-a")
	}
	if hub.wakeup.merged.Load() != 99 || hub.wakeup.noPeer.Load() != 1 || hub.wakeup.unavailable.Load() != 1 {
		t.Fatal("unexpected notification counters")
	}
	hub.declare("daemon-a", 3, false)
	hub.declare("daemon-a", 2, true)
	if hub.canSend("daemon-a", hub.peers["daemon-a"]) {
		t.Fatal("stale declaration re-enabled wakeup")
	}
}

func TestWakeupCommitAndRollback(t *testing.T) {
	l := newCollabL1(t)
	l.config.wakeup = true
	l.reopen()
	l.setup()
	hub := &l.app.collabHub
	a, b := &collabPeer{wakeup: make(chan struct{}, 1)}, &collabPeer{wakeup: make(chan struct{}, 1)}
	// These synthetic peers have no socket writer.
	hub.peers = map[string]*collabPeer{"daemon-a": a, "daemon-b": b}
	hub.declare("daemon-b", 1, true)
	defer func() { hub.peers = nil }()
	l.write(l.space+"/messages", "user-a", "committed-message", Object{"text": "Review this"}, 202)
	if len(a.wakeup) != 1 || len(b.wakeup) != 0 {
		t.Fatal("expected exactly one hint for the space's daemon")
	}
	<-a.wakeup
	request := l.app.newCollabRequest(&model.CollabInput{})
	rollback := errors.New("rollback")
	err := l.app.transactCollab(t.Context(), request, func() error {
		_, err := request.Event("notice:rolled-back", "message", strings.TrimPrefix(l.space, "/spaces/"), 1,
			Object{"work_id": "rolled-back", "daemon_id": "daemon-a"})
		if err != nil {
			return err
		}
		if len(a.wakeup) != 0 {
			t.Fatal("hint before commit")
		}
		return rollback
	})
	if !errors.Is(err, rollback) || len(a.wakeup) != 0 {
		t.Fatalf("rollback returned %v with %d hints", err, len(a.wakeup))
	}
	// A saturated writer cannot delay the HTTP operation or overfill its queue.
	a.wakeup <- struct{}{}
	l.write(l.space+"/messages", "user-a", "saturated-writer", Object{"text": "Still accepted"}, 202)
	if len(a.wakeup) != 1 || len(b.wakeup) != 0 {
		t.Fatal("unexpected pending hints with a saturated writer")
	}
}

func TestWakeupWriterPrioritizesDuePingUnderLoad(t *testing.T) {
	peer := &collabPeer{wakeup: make(chan struct{}, 1)}
	tick := make(chan time.Time, 1)
	var pings, hints int
	tick <- time.Now()
	peer.wakeup <- struct{}{}
	lost, expired := peer.serveWrites(nil, nil, tick, func() error {
		pings++
		return nil
	}, func() error {
		hints++
		if pings != hints {
			t.Fatalf("sent hint %d with only %d due pings sent", hints, pings)
		}
		if hints == 100 {
			return errors.New("hint write failed")
		}
		tick <- time.Now()
		peer.wakeup <- struct{}{}
		return nil
	})
	if !lost || expired || pings != 100 || hints != 100 {
		t.Fatalf("unexpected outcome: lost=%t expired=%t pings=%d hints=%d", lost, expired, pings, hints)
	}
}
