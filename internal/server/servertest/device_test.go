package servertest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"connie/internal/protocol/devicerpc"

	"github.com/gorilla/websocket"
)

func approvalBody(t *testing.T, req devicerpc.Request) Object {
	t.Helper()
	var body Object
	if req.Method != "approval" || json.Unmarshal(req.Approval, &body) != nil {
		t.Fatal("expected a device approval")
	}
	return body
}

func TestDeviceCallsAreConnectionScoped(t *testing.T) {
	l := newCollabL1(t)
	pair := &devicerpc.Pairing{Daemon: "daemon-a", Origin: "http://127.0.0.1:8788", Key: devicerpc.Nonce()}
	l.opts.Device = pair
	l.registry[rules.Digest([]byte("daemon-a"))]["owner_id"] = "local-user"
	l.reopen()
	_, listener := startDaemonTestServer(t, l.app, time.Second)
	const path = "/daemons/daemon-a/connect"
	client := devicerpc.Nonce()
	headers := http.Header{}
	headers.Set(devicerpc.Header, client)
	headers.Set("Authorization", "Bearer daemon-a")
	dialer := websocket.Dialer{HandshakeTimeout: time.Second, NetDialContext: listener.dial}
	conn, resp, err := dialer.DialContext(t.Context(), "ws://127.0.0.1"+collabURL+path, headers)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	defer conn.Close()
	channel := pair.Channel(client, resp.Header.Get(devicerpc.Header))
	if channel == nil {
		t.Fatal("missing device handshake")
	}
	waitDaemonActivity(t, l.app, "online")
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	hub := l.app.Push
	if _, status := hub.Call(t.Context(), "daemon-b", devicerpc.Request{}); status != 503 {
		t.Fatal("routed to another device")
	}
	start := func(ctx context.Context, method string) <-chan int {
		result := make(chan int, 1)
		go func() {
			body, status := hub.Call(ctx, pair.Daemon, devicerpc.Request{Method: method})
			if status == 200 && body["method"] != method {
				status = 500
			}
			result <- status
		}()
		return result
	}
	var last uint64
	read := func() devicerpc.Request {
		t.Helper()
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		req, err := channel.DecodeRequest(raw, last)
		if err != nil {
			t.Fatal(err)
		}
		last = req.ID
		return req
	}
	reply := func(req devicerpc.Request) {
		t.Helper()
		raw, _ := json.Marshal(Object{"method": req.Method})
		frame, err := channel.EncodeResponse(devicerpc.Response{ID: req.ID, Status: 200, Body: raw})
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
	}
	if req := read(); req.Method != "ready" {
		t.Fatal("missing authenticated welcome")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	abandoned := start(ctx, "codex_status")
	stale := read()
	cancel()
	if <-abandoned != 503 {
		t.Fatal("cancelled request survived")
	}
	first := start(t.Context(), "list_local_sessions")
	a := read()
	second := start(t.Context(), "codex_settings")
	b := read()
	reply(stale)
	reply(b)
	reply(a)
	if <-first != 200 || <-second != 200 {
		t.Fatal("out of order responses misrouted")
	}
	pending := start(t.Context(), "approval")
	read()
	DialDaemon(t, listener, "daemon-a", path, nil, 101)
	ExpectClose(t, conn, 4002, "daemon_replaced")
	select {
	case code := <-pending:
		if code != 503 {
			t.Fatal("approval transferred to replacement")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("request stranded on disconnect")
	}
	if _, status := hub.Call(t.Context(), pair.Daemon, devicerpc.Request{Method: "approval"}); status != 503 {
		t.Fatal("legacy heartbeat accepted a device call")
	}
}
