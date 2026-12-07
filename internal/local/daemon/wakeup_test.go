package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
	"connie/tests/integration/testserver"
	"github.com/gorilla/websocket"
)

func TestDaemonDiscoversWorkWithHintAndWithOnlyTick(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "tick-only"
		if enabled {
			name = "hint-before-tick"
		}
		t.Run(name, func(t *testing.T) {
			d, listener := wakeupTestDaemon(t, enabled)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			wakeup := make(chan struct{}, 1)
			presenceDone := make(chan struct{})
			dialer := websocket.Dialer{NetDialContext: listener.DialContext, HandshakeTimeout: time.Second}
			go func() {
				defer close(presenceDone)
				d.maintainPresence(ctx, slog.New(slog.DiscardHandler), &dialer, func() {
					select {
					case wakeup <- struct{}{}:
					default:
					}
				})
			}()
			defer func() {
				cancel()
				<-presenceDone
			}()
			// Observe the connect-triggered capability refresh before making work.
			select {
			case <-wakeup:
			case <-ctx.Done():
				t.Fatal("presence did not connect")
			}
			ticks := make(chan time.Time, 1)
			cycles := make(chan error, 8)
			loopDone := make(chan struct{})
			go func() {
				defer close(loopDone)
				_ = runCycles(ctx, nil, ticks, wakeup, func() {
					err := d.Cycle(ctx)
					select {
					case cycles <- err:
					case <-ctx.Done():
					}
				})
			}()
			defer func() {
				cancel()
				<-loopDone
			}()
			awaitCycle := func() {
				t.Helper()
				select {
				case err := <-cycles:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("expected a completed Cycle")
				}
			}
			awaitCycle()
			var project struct {
				ID string `json:"space_id"`
			}
			if err := d.asRole(ctx, "user-test", http.MethodPost, collabclient.Route("spaces"), "create", object{"name": "Wakeup test"}, &project); err != nil {
				t.Fatal(err)
			}
			if !enabled {
				select {
				case err := <-cycles:
					t.Fatalf("unexpected Cycle before tick: %v", err)
				case <-time.After(20 * time.Millisecond):
				}
				ticks <- time.Now()
			}
			awaitCycle()
			router, found, err := d.get(localstore.Router, project.ID)
			if err != nil || !found || router.Claim == "" || router.State != "running" {
				t.Fatalf("expected HTTP claim and start after the scan: %+v, %v", router, err)
			}
		})
	}
}

func wakeupTestDaemon(t *testing.T, enabled bool) (*Daemon, *testserver.PipeListener) {
	t.Helper()
	root := t.TempDir()
	scope := object{"directories": []string{root}, "actions": []string{"edit"}}
	config, err := json.Marshal(object{
		"mock": false, "fixture_bearer": "disabled", "executors": []any{}, "mock_sources": []any{},
		"artifact_media_types": []string{"text/plain"}, "collab_ws_wakeup": enabled,
		"collab_credentials": []object{
			{"bearer_hash": digest([]byte("user-test")), "bearer_segments": 1, "role": "user", "subject": "owner"},
			{"bearer_hash": digest([]byte("daemon-test")), "bearer_segments": 1, "role": "daemon",
				"subject": "controller", "owner_id": "owner", "daemon_id": "daemon-a", "scope": scope},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	app, err := testserver.Open(config, root)
	if err != nil {
		t.Fatal(err)
	}
	listener := testserver.NewPipeListener()
	server := &http.Server{Handler: app}
	go func() { _ = server.Serve(listener) }()
	runtime := host.New(t.Context(), "", "", "app-server", true)
	t.Cleanup(func() {
		_ = server.Close()
		_ = app.Close()
		runtime.Close()
	})
	d := &Daemon{Store: setupStore(t), Host: runtime, HTTP: localTransport(app), ID: "daemon-a", Token: "daemon-test", Mode: "mock"}
	return d, listener
}
