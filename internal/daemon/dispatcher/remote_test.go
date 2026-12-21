package dispatcher

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"connie/internal/daemon/runtime"
	"connie/internal/daemon/team"
	"connie/internal/protocol/devicerpc"
	"connie/internal/serverapi"
)

func TestResolveProfileAction(t *testing.T) {
	for _, name := range runtime.Local().ListControlledAgentTypes() {
		for _, want := range []string{"settings", "scan", "history", "save", "login", "status"} {
			got, action := resolveProfileAction(name + "_" + want)
			if got != name || action != want {
				t.Fatalf("profile command %s_%s: %q %q", name, want, got, action)
			}
		}
	}
	for _, method := range []string{"login", "codex_", "codex_shutdown", "codex_login_extra", "other_settings", "claude_code_history", "trae_login", "_history"} {
		if name, action := resolveProfileAction(method); name != "" || action != "" {
			t.Fatalf("unexpected profile method %q", method)
		}
	}
}

func TestDeviceAuthorization(t *testing.T) {
	agentType := runtime.DefaultAgentType
	var access *serverapi.DeviceAccess
	rt := team.NewHost(t.Context(), team.HostConfig{Mock: true})
	t.Cleanup(rt.Close)
	d := &Dispatcher{Device: rt.GetDeviceControl()}
	var shutdown func()
	d.Team, shutdown = team.New(team.Config{Ready: func() bool { return false }})
	defer shutdown()
	check := func(method string, owner bool, want int) {
		t.Helper()
		req := devicerpc.Request{Method: method, Space: "project", OwnerVerified: owner}
		switch method {
		case "approval":
			req.Approval = json.RawMessage(`{"action":"status"}`)
		case "attach_local_session":
			req.Session = "session"
		}
		if _, status := d.DispatchRemote(t.Context(), access, req); status != want {
			t.Fatalf("%s owner=%v: got %d, want %d", method, owner, status, want)
		}
	}
	check("approval", true, 403)
	access = &serverapi.DeviceAccess{Local: true}
	check("approval", false, 200)
	check("approval", true, 403)
	// Only authorized session requests reach the service's readiness check.
	check("list_local_sessions", false, 409)
	check("attach_local_session", false, 409)
	for _, req := range []devicerpc.Request{
		{Method: "list_local_sessions", Space: "project", Session: "session"},
		{Method: "attach_local_session", Space: "project"},
		{Method: "attach_local_session", Session: "session"},
	} {
		if _, status := d.DispatchRemote(t.Context(), access, req); status != 400 {
			t.Errorf("malformed %s: got %d, want 400", req.Method, status)
		}
	}
	check(agentType+"_save", false, 403)
	access.Google = true
	check("approval", false, 403)
	check("approval", true, 200)
	for _, method := range []string{"shutdown", "member_credential", "controlled_send", "workbench_login"} {
		check(method, false, 400)
	}
	access.Local = false
	check("approval", true, 403)
	access.Allow = []string{"approvals"}
	check("approval", true, 200)
	check(agentType+"_history", false, 403)
	check("list_local_sessions", false, 403)
	access.Allow = []string{"sessions"}
	check("attach_local_session", false, 409)
	check(agentType+"_history", false, 403)
	check("approval", true, 403)
	access.Allow = []string{agentType}
	check(agentType+"_status", false, 200)
	check("claude_code_history", false, 403)
	check("trae_save", false, 403)
	check(agentType+"_unknown", false, 403)
	check("shutdown", false, 403)
}

func TestProfileHistoryReturnsOnlySessionTitles(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	const native = "01900000-0000-4000-a000-000012345678"
	const title = "Review the release plan"
	dir := filepath.Join(home, "sessions", "2026", "12", "01")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path string, row any) {
		t.Helper()
		body, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, append(body, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "rollout-"+native+".jsonl"), object{
		"type": "session_meta", "payload": object{"id": native, "cwd": home},
	})
	write(filepath.Join(home, "session_index.jsonl"), object{"id": native, "thread_name": title})
	t.Setenv("CODEX_THREAD_ID", native)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("TRAECLI_SESSION_INBOX", "")
	id, agentType := runtime.Local().DetectSession(os.Getenv)
	if id == "" || id == native || agentType != "codex" {
		t.Fatal("unexpected session identity")
	}
	rt := team.NewHost(t.Context(), team.HostConfig{Mock: true})
	t.Cleanup(rt.Close)
	d := &Dispatcher{Device: rt.GetDeviceControl()}
	access := &serverapi.DeviceAccess{Google: true, Allow: []string{agentType}}
	got, status := d.DispatchRemote(t.Context(), access, devicerpc.Request{Method: agentType + "_history"})
	response, ok := got.(object)
	history, valid := response["history"].(map[string]string)
	if status != 200 || !ok || !valid || len(response) != 1 || len(history) != 1 || history[id] != title {
		t.Fatalf("expected one logical session ID and title, got HTTP %d: %v", status, got)
	}
}

func TestLocalApprovalRequiresOwner(t *testing.T) {
	d := &Dispatcher{}
	access := &serverapi.DeviceAccess{Local: true}
	for _, action := range []string{"approve", "approve_session", "spawn", "spawn_remember", "enable_spawn"} {
		body, err := json.Marshal(object{"action": action, "id": "project", "request_id": "one", "binding_hash": "hash", "owner_verified": true})
		if err != nil {
			t.Fatal(err)
		}
		req := devicerpc.Request{Method: "approval", Space: "project", Approval: body}
		if _, status := d.DispatchRemote(t.Context(), access, req); status != 403 {
			t.Fatalf("unverified %s returned %d", action, status)
		}
	}
}

func TestWebSocketApprovalScope(t *testing.T) {
	d := &Dispatcher{}
	access := &serverapi.DeviceAccess{Local: true, Google: true}
	req := devicerpc.Request{Method: "approval", Space: "project", OwnerVerified: true, Approval: json.RawMessage(`{"action":"enable_spawn","request_id":"one","id":"project"}`)}
	if _, status := d.DispatchRemote(t.Context(), access, req); status != 200 {
		t.Fatalf("verified owner returned %d", status)
	}
	req.Space = "another"
	if _, status := d.DispatchRemote(t.Context(), access, req); status != 400 {
		t.Fatalf("mismatched project returned %d", status)
	}
}

func TestWebSocketSessionRequests(t *testing.T) {
	d := &Dispatcher{}
	access := &serverapi.DeviceAccess{Local: true}
	for _, req := range []devicerpc.Request{
		{Method: "list_local_sessions"},
		{Method: "list_local_sessions", Space: "project", Session: "unexpected"},
		{Method: "attach_local_session", Space: "project"},
	} {
		if _, status := d.DispatchRemote(t.Context(), access, req); status != 400 {
			t.Fatalf("invalid %s returned %d", req.Method, status)
		}
	}
}
