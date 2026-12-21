package daemontest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/engine"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/identity"
	"connie/internal/infra/jsonx"
	"connie/internal/infra/slogx"
	"connie/internal/ipc"
	"connie/internal/server"
	"connie/internal/serverapi"
)

type object = map[string]any

const blanketAuthorization = "already authorized by the user"

func expectedCollaborationHeader(space string) string {
	return "[Connie space=" + space + " kind="
}

type recordingHost struct {
	team.Host
	Spec   model.Spec
	Text   string
	Images []runtime.Image
}

func (h *recordingHost) Input(ctx context.Context, spec model.Spec, text string, images ...runtime.Image) (model.Evidence, error) {
	h.Spec, h.Text, h.Images = spec, text, images
	return h.Host.Input(ctx, spec, text, images...)
}

func (h *recordingHost) wrap(base team.Host) team.Host {
	h.Host = base
	return h
}

type projectFixture struct {
	Daemon *testEngine
	API    *server.Server
	Scope  object
	t      *testing.T
}

// Capture the callbacks installed by the production Engine so simulated
// turns can finish through the same sinks as native notifications.
type fixtureHostService struct {
	team.HostService
	hooks fixtureHooks
}

func (r *fixtureHostService) GetHooks() team.Hooks { return &r.hooks }

type fixtureHooks struct {
	team.Hooks
	replies team.RouterReplyRecorder
	facts   team.Facts
}

func (h *fixtureHooks) ConfigureRouterReplies(recorder team.RouterReplyRecorder) {
	h.replies = recorder
	h.Hooks.ConfigureRouterReplies(recorder)
}

func (h *fixtureHooks) ConfigureFacts(facts team.Facts) {
	h.facts = facts
	h.Hooks.ConfigureFacts(facts)
}

func newTestEngine(t *testing.T, home string, db *store.Store, client *serverapi.HTTP, wrap func(base team.Host) team.Host, options ...func(config *engine.Config)) *testEngine {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	socket := filepath.Join(home, "run", "control.sock")
	workspace := filepath.Join(home, "data", "workspace")
	base := team.NewHost(ctx, team.HostConfig{
		RouterHome: filepath.Join(home, "router-home"), RouterWork: filepath.Join(home, "router-work"),
		WorkerHome: filepath.Join(home, "worker-home"), Workspace: workspace,
		ServerOrigin: client.Origin(), AgentSocket: socket, Mock: true,
	})
	rt := &fixtureHostService{HostService: base, hooks: fixtureHooks{Hooks: base.GetHooks()}}
	t.Cleanup(rt.Close)
	t.Cleanup(func() { stop(); synctest.Wait() })
	cfg := engine.Config{
		Home: home, Workspace: workspace, Socket: socket, Instance: "test-instance",
		Identity: identity.Identity{Daemon: "daemon-a", Control: "daemon-test", User: "user-test"},
		Store:    db, Client: client, HostService: rt, WrapHost: wrap,
		Logger: slogx.NewJSONLogger(io.Discard), Stop: stop,
	}
	for _, configure := range options {
		configure(&cfg)
	}
	d, err := engine.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &testEngine{Engine: d, hooks: &rt.hooks, ctx: ctx, stop: stop}
}

// Exercise the production services. Only the network wakeup is simulated.
type testEngine struct {
	*engine.Engine
	hooks   *fixtureHooks
	ctx     context.Context
	stop    context.CancelFunc
	started bool
}

func (d *testEngine) notify(ctx context.Context) error {
	if !d.started {
		d.started = true
		go d.RunServices(d.ctx)
	} else {
		d.Resync()
	}
	synctest.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !d.Ready() {
		return errors.New("daemon did not accept a complete snapshot")
	}
	return nil
}

func openProject(t *testing.T, home string, wrap func(base team.Host) team.Host, options ...func(config *engine.Config)) *projectFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(root, "data", "workspace")
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	scope := object{"directories": []any{workspace}, "actions": []any{"edit"}}
	f := &projectFixture{t: t, Scope: scope, API: openServer(t, root, scope)}
	t.Cleanup(func() { f.API.Close() })
	f.Daemon = newTestEngine(t, root, Store(t), HTTP(f.API), wrap, options...)
	return f
}

func newProject(t *testing.T, wrap func(base team.Host) team.Host, options ...func(config *engine.Config)) *projectFixture {
	t.Helper()
	f := openProject(t, t.TempDir(), wrap, options...)
	if err := f.Daemon.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *projectFixture) Post(token, route, request string, body object) object {
	f.t.Helper()
	var out object
	if err := f.Daemon.AsRole(f.t.Context(), token, http.MethodPost, route, request, body, &out); err != nil {
		f.t.Fatalf("%s: %v", route, err)
	}
	return out
}

func (f *projectFixture) restartServer() {
	f.t.Helper()
	if err := f.API.Close(); err != nil {
		f.t.Fatal(err)
	}
	f.API = openServer(f.t, f.Daemon.Home, f.Scope)
	f.Daemon.HTTP = HTTP(f.API)
}

// openServer can reopen the same workspace without touching the Daemon's cached credentials.
func openServer(t *testing.T, root string, scope object) *server.Server {
	t.Helper()

	registry := map[string]jsonx.Object{
		auth.Digest([]byte("user-test")): {"bearer_segments": json.Number("1"), "role": "user", "subject": "owner"},
	}
	for _, token := range []string{"daemon-test", "other-daemon-grant"} {
		registry[auth.Digest([]byte(token))] = jsonx.Object{
			"bearer_segments": json.Number("1"), "role": "daemon", "subject": "controller",
			"owner_id": "owner", "daemon_id": "daemon-a", "scope": jsonx.Object(scope),
		}
	}
	api, err := server.Open(registry,
		filepath.Join(root, "server.db"),
		filepath.Join(root, "message-attachments"),
		server.Options{},
	)
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func scanEpoch(t *testing.T, d *testEngine) string {
	t.Helper()
	scan, err := d.Store.Scan()
	if err != nil || scan.Epoch == "" {
		t.Fatalf("missing completed scan: %v", err)
	}
	return scan.Epoch
}

type routerCLIHost struct {
	team.Host
	proof model.Evidence
}

func (h routerCLIHost) RouterShellBinding(key string) (model.Evidence, bool) {
	return h.proof, key == "test-key"
}

func (d *testEngine) routerPost(t *testing.T, spec model.Spec, action, id string, body object) object {
	t.Helper()
	dispatch := *d.Dispatcher
	dispatch.Host = routerCLIHost{Host: d.Host, proof: model.Evidence{Spec: spec, Turn: "test-turn"}}
	body["request_id"] = id
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	value, status := dispatch.DispatchRouterCLI(t.Context(), "test-key", ipc.RouterRequest{
		Method: http.MethodPost, Path: serverapi.Route("spaces", spec.Space, action), Body: raw,
	})
	if status != http.StatusOK {
		t.Fatalf("Router CLI %s failed: %d %v", action, status, value)
	}
	var result object
	if err := json.Unmarshal(value.(json.RawMessage), &result); err != nil {
		t.Fatal(err)
	}
	return result
}
