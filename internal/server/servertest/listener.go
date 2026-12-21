package servertest

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Use an in-process listener so the HTTP upgrade can run in offline sandboxes.
type Listener struct {
	incoming chan net.Conn
	done     chan struct{}
}

func (l Listener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.incoming:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l Listener) Close() error {
	close(l.done)
	return nil
}

func (l Listener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func (l Listener) dial(ctx context.Context, network, address string) (net.Conn, error) {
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

func DialDaemon(t *testing.T, listener Listener, secret, path string, headers http.Header, status int) *websocket.Conn {
	t.Helper()
	if headers == nil {
		headers = make(http.Header)
	}
	if secret != "" {
		headers.Set("Authorization", "Bearer "+secret)
	}
	dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second, NetDialContext: listener.dial}
	conn, response, err := dialer.DialContext(t.Context(), "ws://127.0.0.1/v1/collab"+path, headers)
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

func ExpectClose(t *testing.T, conn *websocket.Conn, code int, reason string) {
	t.Helper()
	_, _, err := conn.ReadMessage()
	CheckClose(t, err, code, reason)
}

func CheckClose(t *testing.T, err error, code int, reason string) {
	t.Helper()
	var closed *websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != code || closed.Text != reason {
		t.Fatalf("expected close %d %s, got %v", code, reason, err)
	}
}

func NewListener() Listener {
	return Listener{incoming: make(chan net.Conn), done: make(chan struct{})}
}
