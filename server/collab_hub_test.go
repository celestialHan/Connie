package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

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

func (l daemonTestListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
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
	l.opts.Now = time.Now
	l.config.collab[collabDigest([]byte("daemon-b"))]["expires_at"] = json.Number(strconv.FormatInt(time.Now().Add(-time.Second).UnixMilli(), 10))
	expiry := time.Now().Add(time.Second)
	l.config.collab[collabDigest([]byte("daemon-a"))]["expires_at"] = json.Number(strconv.FormatInt(expiry.UnixMilli(), 10))
	l.reopen()
	_, listener := startDaemonTestServer(t, l.app, time.Second)
	dialDaemonTest(t, listener, "daemon-b", "/daemons/daemon-b/connect", nil, 403)
	const path = "/daemons/daemon-a/connect"
	conn := dialDaemonTest(t, listener, "daemon-a", path, nil, 101)
	expectDaemonClose(t, conn, 4004, "credential_expired")
	dialDaemonTest(t, listener, "daemon-a", path, nil, 403)
}
