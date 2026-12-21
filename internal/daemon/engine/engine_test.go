package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/identity"
	"connie/internal/infra/slogx"
	"connie/internal/ipc"
	"connie/internal/serverapi"
)

func newTestEngine(t *testing.T, ctx context.Context, home, instance string, stop context.CancelFunc) *Engine {
	t.Helper()
	client, err := serverapi.New("http://127.0.0.1:8788")
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(home, "control.sock")
	rt := team.NewHost(ctx, team.HostConfig{ServerOrigin: client.Origin(), AgentSocket: socket, Mock: true})
	t.Cleanup(rt.Close)
	d, err := New(Config{
		Home: home, Workspace: filepath.Join(home, "data", "workspace"), Socket: socket, Instance: instance,
		Identity: identity.Identity{Daemon: "test-daemon", User: "test-token", Control: "test-control"},
		Store:    daemontest.Store(t), Client: client, HostService: rt,
		Logger: slogx.NewJSONLogger(io.Discard), Stop: stop,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestNewEngineUnmanagedInstance(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	d := newTestEngine(t, ctx, t.TempDir(), "", stop)
	if d.Instance == "" {
		t.Fatal("missing local worker instance ID")
	}
	reply, status := d.local.Handle(ctx, []byte(`{"op":"status"}`))
	if status != 200 || reply.(object)["instance"] != "" || reply.(object)["host_mode"] != "mock" {
		t.Fatalf("unexpected unmanaged status: %v", reply)
	}
	if _, err := os.Lstat(d.local.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no listener before Run, got %v", err)
	}
}

func TestReconnectKeepsCredentialsUntilDatabaseEpochChanges(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	d := newTestEngine(t, ctx, t.TempDir(), "instance", stop)
	issued := 0
	d.HTTP = daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issued++
		json.NewEncoder(w).Encode(object{"token": "role-token", "expires_at": time.Now().Add(time.Hour).UnixMilli()})
	}))
	read := func(want int) {
		t.Helper()
		if _, err := d.RouterCredential(ctx, "space", "claim"); err != nil || issued != want {
			t.Fatalf("issued %d credentials, want %d: %v", issued, want, err)
		}
	}
	d.observeEpoch("original")
	d.ready.Store(true)
	read(1)
	d.observeEpoch("original")
	if !d.Ready() {
		t.Fatal("reconnect interrupted the running daemon")
	}
	read(1)
	d.observeEpoch("replacement")
	if d.Ready() {
		t.Fatal("new database accepted work before a complete snapshot")
	}
	read(2)
}

func TestIntegrationIPCShutdown(t *testing.T) {
	// Keep the socket path short enough for macOS.
	dir, err := os.MkdirTemp("/tmp", "connie-engine-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	d := newTestEngine(t, runCtx, dir, "test-instance", stop)
	stopIPC, err := d.local.Listen()
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skipf("Unix socket unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() {
		<-runCtx.Done()
		stopped <- stopIPC()
	}()

	var reply map[string]string
	err = ipc.Call(ctx, d.local.Socket, "test-token", object{"op": "shutdown"}, &reply)
	if err != nil || reply["state"] != "stopping" || reply["instance"] != "test-instance" {
		t.Errorf("shutdown response: %v, %v", reply, err)
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("IPC did not stop")
	}
	if _, err := os.Lstat(d.local.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected socket removal, got %v", err)
	}
}

func TestRouterReplyProceedsWhileReceiptIsBlocked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	d := newTestEngine(t, ctx, t.TempDir(), "instance", cancel)
	blocked, release, replied := make(chan struct{}), make(chan struct{}), make(chan struct{})
	d.HTTP = daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case d.Path() + "/capabilities":
			json.NewEncoder(w).Encode(object{})
		case d.Path() + "/work":
			json.NewEncoder(w).Encode(object{"server_epoch": "epoch", "items": []object{}, "claims": []object{}, "scan_complete": true})
		case d.Path() + "/receipts":
			close(blocked)
			select {
			case <-ctx.Done():
				return
			case <-release:
			}
			json.NewEncoder(w).Encode(object{"work_id": "work"})
		case serverapi.Route("tokens"):
			json.NewEncoder(w).Encode(auth.Credential{Token: "router", Expires: time.Now().Add(time.Hour).UnixMilli()})
		case serverapi.Route("spaces", "space", "log"):
			json.NewEncoder(w).Encode(object{"items": []object{}})
		case serverapi.Route("spaces", "space", "messages", "original", "replies"):
			close(replied)
			json.NewEncoder(w).Encode(object{})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	if err := d.Store.Transaction(func(tx *store.Tx) error {
		return tx.Save(store.Outbox, "receipt", object{"work_id": "work", "payload": object{"work_id": "work"}})
	}); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); d.RunServices(ctx) }()
	defer func() { close(release); cancel(); <-done }()
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("outbox did not send")
	}
	r := model.Execution{ID: "space", Space: "space", State: "running", Spec: model.Spec{Claim: "claim"}}
	if err := d.Store.SaveExecution(store.Router, r); err != nil {
		t.Fatal(err)
	}
	d.outbox.RecordReply(model.RouterReply{Space: r.Space, Claim: r.Claim, MessageID: "original", Text: "answer"})
	select {
	case <-replied:
	case <-ctx.Done():
		t.Fatal("Router reply waited on a receipt or another scan")
	}
}
