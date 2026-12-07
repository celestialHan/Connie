package integration

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"connie/internal/local/collabclient"
	"connie/internal/pkg/wirejson"
	"connie/internal/server/service"
	"connie/tests/integration/testserver"
	"github.com/gorilla/websocket"
)

type wakeupAPI struct {
	client *collabclient.HTTP
	t      *testing.T
}

const wakeupDaemonPath = "/v1/collab/daemons/test-daemon"

func (a wakeupAPI) call(path, bearer string, body wirejson.Object) wirejson.Object {
	a.t.Helper()
	method := http.MethodGet
	var payload any
	if body != nil {
		method, payload = http.MethodPost, body
	}
	ctx, cancel := context.WithTimeout(a.t.Context(), 3*time.Second)
	defer cancel()
	data, err := a.client.Request(ctx, method, path, bearer, payload, 1<<20)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
	value, err := wirejson.Decode(data)
	out, ok := value.(wirejson.Object)
	if err != nil || !ok {
		a.t.Fatalf("%s response is not an object: %v", path, err)
	}
	return out
}

func startWakeupAPI(t *testing.T, root string, enabled bool) (wakeupAPI, *testserver.PipeListener) {
	t.Helper()
	config := wirejson.Object{
		"mock": false, "fixture_bearer": "fixture", "executors": []any{},
		"mock_sources": []any{}, "artifact_media_types": []string{"text/plain"}, "collab_ws_wakeup": enabled,
		"collab_credentials": []wirejson.Object{
			{"bearer_hash": service.Digest([]byte("user-token")), "bearer_segments": 1, "role": "user", "subject": "owner"},
			{"bearer_hash": service.Digest([]byte("daemon-token")), "bearer_segments": 1, "role": "daemon",
				"subject": "controller", "owner_id": "owner", "daemon_id": "test-daemon",
				"scope": wirejson.Object{"directories": []string{root}, "actions": []string{"edit"}}},
		},
	}
	app, err := testserver.Open(wirejson.JSONBytes(config), root)
	if err != nil {
		t.Fatal(err)
	}
	listener := testserver.NewPipeListener()
	server := &http.Server{Handler: app}
	go func() { _ = server.Serve(listener) }()
	transport := &http.Transport{DialContext: listener.DialContext}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		_ = server.Close()
		_ = app.Close()
	})
	client := collabclient.NewWithClient("http://connie.invalid", &http.Client{Transport: transport})
	return wakeupAPI{client: client, t: t}, listener
}

func TestWakeupCompatibilityAndHTTPFallback(t *testing.T) {
	for _, scenario := range []struct {
		name           string
		server, daemon bool
		discardAll     bool
	}{
		{"old-server-old-daemon", false, false, true},
		{"old-server-new-daemon", false, true, true},
		{"new-server-old-daemon", true, false, true},
		{"new-server-new-daemon", true, true, false},
		{"new-server-disconnect-after-commit", true, true, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			api, listener := startWakeupAPI(t, t.TempDir(), scenario.server)
			caps := wirejson.Object{"tools": []string{"codex"}, "resume": true, "orphan_reconcile": true, "http_fallback": false}
			if scenario.daemon {
				caps["ws_wakeup"] = true
			}
			report := api.call(wakeupDaemonPath+"/capabilities", "daemon-token", wirejson.Object{"request_id": "caps", "capabilities": caps})
			negotiated := scenario.server && scenario.daemon
			if report["ws_wakeup"] != negotiated || report["http_fallback"] != true {
				t.Fatal(report)
			}
			conn, hints, stopped := connectWakeupTestDaemon(t, listener, scenario.daemon, negotiated)
			project := api.call("/v1/collab/spaces", "user-token", wirejson.Object{"request_id": "create", "name": "Wakeup project"})
			space := "/v1/collab/spaces/" + wirejson.Str(project, "space_id")
			message := api.call(space+"/messages", "user-token", wirejson.Object{"request_id": "message", "text": "Run the integration check"})
			if scenario.discardAll {
				// Close after durable writes, without using any frame to schedule the HTTP scan.
				_ = conn.Close()
				<-stopped
				if !negotiated && len(hints) != 0 {
					t.Fatal("unnegotiated peer received a hint")
				}
			} else {
				select {
				case frame := <-hints:
					if frame != wirejson.WorkAvailable {
						t.Fatalf("unexpected frame %q", frame)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("hint did not arrive while no HTTP scan was running")
				}
			}
			completeWakeupTestWork(t, api, wirejson.Str(message, "message_id"))
		})
	}
}

func TestWakeupCapabilityReplayAfterRestart(t *testing.T) {
	root := t.TempDir()
	path := wakeupDaemonPath + "/capabilities"
	body := wirejson.Object{"request_id": "caps", "capabilities": wirejson.Object{"tools": []string{"codex"}, "ws_wakeup": true}}
	t.Run("before restart", func(t *testing.T) {
		api, _ := startWakeupAPI(t, root, true)
		if out := api.call(path, "daemon-token", body); out["ws_wakeup"] != true || out["http_fallback"] != true {
			t.Fatal(out)
		}
	})
	t.Run("after restart", func(t *testing.T) {
		api, listener := startWakeupAPI(t, root, true)
		if out := api.call(path, "daemon-token", body); out["ws_wakeup"] != true || out["http_fallback"] != true {
			t.Fatal(out)
		}
		_, hints, _ := connectWakeupTestDaemon(t, listener, true, true)
		api.call("/v1/collab/spaces", "user-token", wirejson.Object{"request_id": "create", "name": "Work after restart"})
		select {
		case frame := <-hints:
			if frame != wirejson.WorkAvailable {
				t.Fatalf("unexpected frame %q", frame)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("replayed capability did not restore wakeup hints")
		}
	})
	t.Run("after restart with wakeup disabled", func(t *testing.T) {
		api, _ := startWakeupAPI(t, root, false)
		if out := api.call(path, "daemon-token", body); out["ws_wakeup"] != false || out["http_fallback"] != true {
			t.Fatal(out)
		}
	})
}

func connectWakeupTestDaemon(t *testing.T, listener *testserver.PipeListener, advertise, negotiated bool) (*websocket.Conn, <-chan string, <-chan struct{}) {
	t.Helper()
	dialer := websocket.Dialer{NetDialContext: listener.DialContext, HandshakeTimeout: time.Second}
	headers := http.Header{"Authorization": {"Bearer daemon-token"}}
	if advertise {
		headers.Set(wirejson.WakeupVersionHeader, wirejson.WakeupVersion)
	}
	conn, response, err := dialer.DialContext(t.Context(), "ws://connie.invalid"+wakeupDaemonPath+"/connect", headers)
	if response != nil {
		defer response.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if response.StatusCode != 101 || (response.Header.Get(wirejson.WakeupVersionHeader) == "1") != negotiated {
		t.Fatalf("unexpected connect response: %s", response.Status)
	}
	pong, stopped := make(chan struct{}, 1), make(chan struct{})
	hints := make(chan string, 2)
	conn.SetPongHandler(func(payload string) error {
		pong <- struct{}{}
		return nil
	})
	go func() {
		defer close(stopped)
		for {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if kind == websocket.TextMessage {
				select {
				case hints <- string(data):
				default:
				}
			}
		}
	}()
	if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pong:
	case <-time.After(time.Second):
		t.Fatal("Server peer did not start reading")
	}
	return conn, hints, stopped
}

func completeWakeupTestWork(t *testing.T, api wakeupAPI, message string) {
	t.Helper()
	if message == "" {
		t.Fatal("missing message ID")
	}
	work := api.call(wakeupDaemonPath+"/work", "daemon-token", nil)
	var wake, delivery string
	for _, entry := range wirejson.List(work, "items") {
		item, _ := entry.(wirejson.Object)
		switch {
		case item["kind"] == "wake":
			wake = wirejson.Str(item, "work_id")
		case item["message_id"] == message:
			delivery = wirejson.Str(item, "work_id")
		}
	}
	if wake == "" || delivery == "" {
		t.Fatalf("HTTP did not find wake and delivery: %v", work)
	}
	claim := api.call("/v1/collab/claims", "daemon-token", wirejson.Object{"request_id": "claim", "daemon_id": "test-daemon", "work_id": wake})
	id := wirejson.Str(claim, "claim_id")
	if id == "" || strings.Contains(id, "/") {
		t.Fatal(claim)
	}
	api.call("/v1/collab/claims/"+id+"/events", "daemon-token", wirejson.Object{
		"request_id": "started", "kind": "started", "seq": 1, "evidence": wirejson.Object{"session_id": "router-session"},
	})
	receipt := api.call(wakeupDaemonPath+"/receipts", "daemon-token", wirejson.Object{
		"request_id": "receipt", "work_id": delivery, "delivery_state": "delivered",
		"receipt_id": "integration-receipt", "session_id": "router-session", "claim_id": id,
	})
	if receipt["work_id"] != delivery {
		t.Fatal(receipt)
	}
}
