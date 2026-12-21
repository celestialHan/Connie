package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		dir, declaration, want string
	}{
		{"protocol", `"connie/internal/infra/textnorm"`, ""},
		{"protocol", `"connie/internal/infra/jsonx"`, ""},
		{"infra/jsonx", `"connie/internal/protocol"`, "forbidden"},
		{"protocol", `"connie/internal/server/model"`, "forbidden"},
		{"protocol", `"connie/internal/daemon/team"`, "forbidden"},
		{"infra/textnorm", `"connie/internal/protocol"`, "forbidden"},
		{"daemon/team", `"connie/internal/protocol"`, ""},
		{"server/model", `"connie/internal/protocol"`, ""},
		{"infra/x", `"connie/internal/cli"`, "forbidden"},
		{"infra", `"connie/internal/daemon/team"`, "forbidden"},
		{"infra", `"connie/internal/server"`, "forbidden"},
		{"daemon/team", `"connie/internal/cli"`, "forbidden"},
		{"daemon/outbox", `"connie/internal/daemon/team"`, "forbidden"},
		{"daemon/team", `"connie/internal/daemon/outbox"`, ""},
		{"daemon/team/worker", `"connie/internal/daemon/team"`, "forbidden"},
		{"daemon/runtime", `"connie/internal/daemon/model"`, "forbidden"},
		{"daemon/runtime", `"connie/internal/ipc"`, "forbidden"},
		{"server/service/member", `"connie/internal/daemon/prompt"`, "forbidden"},
		{"daemon/team/router", `"connie/internal/daemon/prompt"`, ""},
		{"daemon/runtime", `"connie/internal/daemon/prompt"`, "forbidden"},
		{"daemon/team", `"connie/internal/daemon/team/internal/sessionlock"`, ""},
		{"daemon/auth", `"connie/internal/daemon/team/internal/sessionlock"`, "forbidden"},
		{"daemon/engine", `"connie/internal/daemon/runtime/private"`, "forbidden"},
		{"daemon/team", `"connie/internal/daemon/team/router"`, "forbidden"},
		{"daemon/dispatcher", `w "connie/internal/daemon/team/worker"`, "forbidden"},
		{"daemon/inbox", `. "connie/internal/daemon/team/router"`, "forbidden"},
		{"daemon/engine", `"connie/internal/daemon/team/worker"`, "forbidden"},
		{"daemon/daemontest", `"connie/internal/daemon/team/router"`, "forbidden"},
		{"daemon/daemontest", `"connie/internal/server"`, ""},
		{"daemon/daemontest", `"connie/internal/server/handler"`, "forbidden"},
		{"daemon/daemontest", `"connie/internal/server/handler/task"`, "forbidden"},
		{"daemon/daemontest", `"connie/internal/server/dal"`, "forbidden"},
		{"daemon/daemontest/sub", `"connie/internal/server"`, "forbidden"},
		{"daemon/engine", `"connie/internal/server/handler"`, "forbidden"},
		{"daemon/engine", `"connie/internal/daemon/team/internal/execution"`, "forbidden"},
		{"daemon/runtime", `"connie/internal/daemon/team"`, "forbidden"},
		{"cli", `"connie/internal/daemon/team"`, "forbidden"},
		{"daemon/engine", `"connie/internal/daemon/runtime/adapter"`, "forbidden"},
		{"cli/collab", `alias "connie/internal/daemon/runtime/adapter"`, "forbidden"},
		{"daemon/team", `"connie/internal/daemon/runtime/adapter"`, "forbidden"},
		{"daemon/runtime", `"connie/internal/daemon/runtime/adapter"`, ""},
		{"daemon/team", `"connie/internal/daemon/runtime"`, ""},
		{"daemon/team", `alias "connie/internal/daemon/team/worker"`, "forbidden"},
		{"daemon/team", `. "connie/internal/daemon/team/router/sub"`, "forbidden"},
		{"daemon/team", `_ "connie/internal/daemon/team/\x77orker"`, "forbidden"},
		{"daemon/team", `"connie/internal/daemon/team/workerutil"`, ""},
		{"daemon/team", `"connie/internal/daemon/team/internal/shared"`, ""},
		{"cli/collab", `agentruntime "connie/internal/daemon/runtime"`, ""},
		{"daemon/engine", `"connie/internal/daemon/team"`, ""},
		{"cli/collab", `"connie/internal/daemon/store"`, "forbidden"},
		{"cli/collab", `"connie/internal/daemon/team"`, "forbidden"},
		{"server", `"connie/internal/cli"`, "forbidden"},
		{"daemon", `"connie/internal/server/service"`, "forbidden"},
		{"server/dal", `"connie/internal/daemon/store"`, "forbidden"},
		{"server", `"connie/internal/identity"`, "forbidden"},
		{"server/handler", `"connie/internal/ipc"`, "forbidden"},
		{"server/service", `"connie/internal/serverapi"`, "forbidden"},
		{"identity", `"connie/internal/cli"`, "forbidden"},
		{"ipc", `"connie/internal/runtime"`, "forbidden"},
		{"ipc", `"connie/internal/daemon/dispatcher"`, "forbidden"},
		{"serverapi", `"connie/internal/daemon/auth"`, "forbidden"},
		{"serverapi", `"connie/internal/server"`, "forbidden"},
		{"infra", `"connie/internal/serverapi"`, "forbidden"},
		{"daemon", `"connie/internal/serverapi"`, ""},
		{"server/dal", `"connie/internal/server/handler"`, "forbidden"},
		{"server/dal", `"connie/internal/server/service/im"`, "forbidden"},
		{"server/service", `"connie/internal/server/handler/task"`, "forbidden"},
		{"server/handler", `"connie/internal/server/dal"`, "forbidden"},
		{"server/handler/task", `alias "connie/internal/server/dal"`, "forbidden"},
		{"server/handler/im/feishuim", `_ "modernc.org/sqlite"`, "forbidden"},
		{"server/service/space", `. "database/\x73ql"`, "forbidden"},
		{"server/service/space", "`connie/internal/server/dal`", ""},
		{"server/handler", `"connie/internal/server/dallas"`, ""},
		{"server/handler", `"connie/internal/server/service/coordination"`, ""},
		{"server/handler/space", `"database/sql"`, "forbidden"},
		{"server/handler/space", `"connie/internal/server/dal/query"`, "forbidden"},
		{"server/service/im", `"modernc.org/sqlite"`, "forbidden"},
		{"server/dal", `"database/sql"`, ""},
		{"cli", `"connie/internal/server"`, ""},
		{"cli", `"connie/internal/runtime"`, ""},
		{"runtime", `"connie/internal/ipc"`, ""},
		{"runtime", `"connie/internal/cli"`, "forbidden"},
		{"runtime", `"connie/internal/server"`, "forbidden"},
		{"daemon/team", `"connie/internal/runtime"`, "forbidden"},
		{"infra", `"connie/internal/runtime"`, "forbidden"},
		{"server", `"connie/internal/runtime"`, "forbidden"},
	} {
		path := "internal/" + tc.dir + "/example_test.go"
		source := []byte("package example\nimport " + tc.declaration)
		found, err := importDiagnostics(path, source)
		if err != nil ||
			(tc.want == "" && len(found) != 0) ||
			(tc.want != "" && (len(found) != 1 || !strings.Contains(found[0], path+":2:") || !strings.Contains(found[0], tc.want))) {
			t.Errorf("%s %s: got %v, err=%v, want %q", path, tc.declaration, found, err, tc.want)
		}
	}
}

func TestHandlerAPICannotImportServices(t *testing.T) {
	const api = "internal/server/handler/api.go"
	if !forbiddenImport(api, "connie/internal/server/service/coordination") || forbiddenImport(api, "connie/internal/server/handler/member") {
		t.Fatal("API must receive HTTP dependencies without importing service packages")
	}
}

func TestDaemonTestHelpersCannotImportServer(t *testing.T) {
	if !forbiddenImport("internal/daemon/daemontest/fixture.go", "connie/internal/server") {
		t.Fatal("non-test files in daemontest must not import the server")
	}
}

func TestImportBoundariesRejectGoSymlink(t *testing.T) {
	root := t.TempDir()
	const link = "internal/server/service/space/probe.go"
	makeDir(t, filepath.Join(root, filepath.Dir(link)))
	target := filepath.Join(root, "source.txt")
	if err := os.WriteFile(target, []byte("package space\nimport _ \"database/sql\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	symlink(t, target, filepath.Join(root, link))
	if err := checkImportBoundaries(root); err == nil || !strings.Contains(err.Error(), link+": Go source symlinks are forbidden") {
		t.Fatalf("expected symlink rejection for %s, got %v", link, err)
	}
}

func TestTeamFactoryBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, target, alias, body string
		allowed                   bool
	}{
		{"router", routerPackage, "", "func newRouter() role { return router.New() }", true},
		{"worker", workerPackage, "", "func newWorker() workerRole { return worker.New() }", true},
		{"alias", workerPackage, "w", "func build() workerRole { return w.New() }", true},
		{"shadow", routerPackage, "r", "func build() role { return r.New() }; func use(r role) { r.HandleInboxEvent() }", true},
		{"obsolete Router contract", routerPackage, "", "func build() Router { return router.New() }", false},
		{"wrong role", routerPackage, "", "func build() workerRole { return router.New() }", false},
		{"concrete field", workerPackage, "", "type Team struct { impl *worker.Worker }", false},
		{"type assertion", routerPackage, "r", "func use(a role) { a.(*r.Router).HandleInboxEvent() }", false},
		{"inferred variable", workerPackage, "", "func use() { s := worker.New(); s.Executor.RunServices() }", false},
		{"method value", workerPackage, "", "var build = worker.New", false},
		{"chained call", workerPackage, "", "func build() workerRole { return worker.New().Executor }", false},
		{"indirect constructor", routerPackage, "", "func build() role { return wrap(router.New) }", false},
		{"untyped return", routerPackage, "", "func build() any { return router.New() }", false},
		{"dot import", routerPackage, ".", "func build() role { return New() }", false},
		{"blank import", workerPackage, "_", "", false},
		{"controlled", workerPackage + "/controlled", "", "func build() workerRole { return controlled.New() }", false},
		{"cooperative", workerPackage + "/cooperative", "", "func build() workerRole { return cooperative.New() }", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := teamDirectory + "/service.go"
			source := []byte("package team\nimport " + tc.alias + " \"" + tc.target + "\"\n" + tc.body)
			found, err := importDiagnostics(path, source)
			if err != nil || (len(found) == 0) != tc.allowed {
				t.Fatalf("allowed=%t, diagnostics=%v, err=%v", tc.allowed, found, err)
			}
		})
	}
}

func TestTeamServiceBoundary(t *testing.T) {
	for _, tc := range []struct {
		file, declaration string
		allowed           bool
	}{
		{"service.go", "type Service interface { HandleInboxEvents() }; func New() Service { return newService() }", true},
		{"service.go", "func New() (Service, func()) { return nil, nil }", true},
		{"service.go", "func New() (Service, *service) { return nil, nil }", false},
		{"service.go", "type service struct{}; func newService() *service { return &service{} }", true},
		{"events.go", "type Events struct{}; func (s *service) HandleInboxEvents() {}", true},
		{"service.go", "type Service struct{ Worker Worker }", false},
		{"service.go", "type Service = service", false},
		{"service.go", "type Exported = *service", false},
		{"service.go", "func New() *service { return nil }", false},
		{"service.go", "func New() any { return nil }", false},
		{"service.go", "func Expose() (*service, error) { return nil, nil }", false},
		{"events.go", "func New() Service { return nil }", false},
		{"events.go", "type Service interface { HandleInboxEvents() }", false},
	} {
		source := []byte("package team\n" + tc.declaration)
		diagnostics, err := importDiagnostics(teamDirectory+"/"+tc.file, source)
		if err != nil || (len(diagnostics) == 0) != tc.allowed {
			t.Errorf("%s: allowed=%t, got %v, err=%v", tc.declaration, tc.allowed, diagnostics, err)
		}
	}
}

func TestRuntimeServiceBoundary(t *testing.T) {
	for _, tc := range []struct {
		file, decl string
		reject     bool
	}{
		{"service.go", "type Service interface{ Probe() }; func Local() Service {return nil}", false},
		{"native.go", "type Service interface{}", true},
		{"service.go", "type Environment interface{}", true},
		{"service.go", "func Local() *service { return nil }", true},
		{"native.go", "func NewSession() {}", true},
		{"native.go", "func (s *Session) Close() {}", true},
		{"providers.go", "func (s Selection) Allows(name string) bool { return true }", false},
		{"providers.go", "func (s Selection) Open() {}", true},
		{"providers.go", "func (s *Selection) Allows(name string) bool { return true }", true},
		{"delivery.go", "func (r ReminderTarget) Allows(name string) bool { return true }", true},
		{"native.go", "func (s *Session) close() {}", false},
		{"native.go", "func (service) CloseSession(*Session) {}", false},
		{"providers.go", "type provider interface { GetAgentType() string }", false},
		{"providers_test.go", "func TestProbe() {}", false},
	} {
		diagnostics, err := importDiagnostics(runtimeDirectory+"/"+tc.file, []byte("package runtime\n"+tc.decl))
		if err != nil || (len(diagnostics) > 0) != tc.reject {
			t.Errorf("%s: %v %v", tc.decl, diagnostics, err)
		}
	}
}

func TestServerServiceBoundary(t *testing.T) {
	for _, tc := range []struct {
		file, decl string
		valid      bool
	}{
		{"service.go", "type Service interface{ Read() };func New() Service {return nil}", true},
		{"service.go", "type Service interface{ Read() };func New() *implementation {return nil}", false},
		{"service.go", "type Service interface{};func Lookup() Service {return nil}", false},
		{"service.go", "type Service struct{}", false},
		{"module.go", "type Service interface{ Read() }", false},
		{"module.go", "type implementation struct{};func (*implementation) Read() {}", true},
		{"module.go", "type Exposed struct{};func (Exposed) Read() {}", false},
		{"module.go", "func Read() {}", false},
	} {
		source := []byte("package space\n" + tc.decl)
		diagnostics, err := importDiagnostics(serviceDirectory+"/space/"+tc.file, source)
		if err != nil || (len(diagnostics) == 0) != tc.valid {
			t.Errorf("%s: got %v, %v", tc.decl, diagnostics, err)
		}
	}
}
