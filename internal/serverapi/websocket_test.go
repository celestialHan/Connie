package serverapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connie/internal/infra/privatefs"
	"connie/internal/protocol/devicerpc"
	"github.com/gorilla/websocket"
)

func TestConnectionPairing(t *testing.T) {
	home := t.TempDir()
	path := devicerpc.Path(home)
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const origin = "http://127.0.0.1:8788"
	check := func(origin, id string, paired bool) *DeviceAccess {
		t.Helper()
		ws, err := NewWebSocket(WebSocketConfig{Home: home, Origin: origin, DaemonID: id})
		if err != nil {
			t.Fatal(err)
		}
		if (ws.pair != nil) != paired || (ws.access != nil) != paired {
			t.Fatalf("unexpected pairing for %s at %s", id, origin)
		}
		return ws.access
	}
	check(origin, "local", false)
	pair := devicerpc.Pairing{Origin: origin, Daemon: "local", Key: devicerpc.Nonce()}
	if err := privatefs.WriteJSON(path, pair); err != nil {
		t.Fatal(err)
	}
	if access := check(origin, "local", true); !access.Local || access.Google {
		t.Fatal("unexpected loopback permissions")
	}
	check(origin, "other", false)
	check("http://127.0.0.1:8787", "local", false)

	pair.Origin, pair.Google, pair.Allow = "https://team.example", true, []string{"sessions"}
	if err := privatefs.WriteJSON(path, pair); err != nil {
		t.Fatal(err)
	}
	access := check(pair.Origin, pair.Daemon, true)
	if access.Local || !access.Google || !access.Allows("sessions") || access.Allows("approvals") {
		t.Fatal("remote permissions must match the device allowlist")
	}

	pair.Key = "invalid"
	if err := privatefs.WriteJSON(path, pair); err != nil {
		t.Fatal(err)
	}
	if _, err := NewWebSocket(WebSocketConfig{Home: home, Origin: pair.Origin, DaemonID: pair.Daemon}); err == nil {
		t.Fatal("invalid pairing should block startup")
	}
}

func TestPresenceRetryDelayIsBounded(t *testing.T) {
	for attempt := range 12 {
		base := min(30*time.Second, time.Second<<attempt)
		lower := max(time.Second, base*4/5)
		upper := min(30*time.Second, base*6/5)
		for range 20 {
			if delay := presenceRetryDelay(attempt); delay < lower || delay > upper {
				t.Fatalf("attempt %d: delay %v outside [%v, %v]", attempt, delay, lower, upper)
			}
		}
	}
}

func TestWebSocketReady(t *testing.T) {
	d := &WebSocket{}
	if !d.Ready() {
		t.Fatal("unpaired daemon should not require a handshake")
	}
	d.pair = &devicerpc.Pairing{}
	if d.Ready() {
		t.Fatal("paired daemon ready before welcome")
	}
	d.online.Store(true)
	if !d.Ready() {
		t.Fatal("paired daemon not ready after welcome")
	}
}

func TestPairedEventsRejectReplayAndPlaintext(t *testing.T) {
	pair := devicerpc.Pairing{Daemon: "daemon", Origin: "http://127.0.0.1:8788", Key: devicerpc.Nonce()}
	channel := pair.Channel(devicerpc.Nonce(), devicerpc.Nonce())
	count := 0
	calls := deviceCalls{channel: channel, stream: true, remote: &WebSocket{feed: EventFeed{Receive: func(batch json.RawMessage) { count++ }}}}
	ready, err := channel.EncodeRequest(devicerpc.Request{ID: 1, Method: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	if err := calls.receive(t.Context(), websocket.BinaryMessage, ready); err != nil {
		t.Fatal(err)
	}
	req := devicerpc.Request{ID: 2, Method: "events", Events: json.RawMessage(`{"after":0,"items":[]}`)}
	frame, err := channel.EncodeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := calls.receive(t.Context(), websocket.BinaryMessage, frame); err != nil {
		t.Fatal(err)
	}
	if err := calls.receive(t.Context(), websocket.BinaryMessage, frame); err == nil {
		t.Fatal("replayed event frame accepted")
	}
	req.ID++
	plain, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := calls.receive(t.Context(), websocket.TextMessage, plain); err == nil || count != 1 {
		t.Fatal("unexpected plaintext or duplicate delivery")
	}
}
