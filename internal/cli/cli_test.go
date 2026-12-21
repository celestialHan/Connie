package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"connie/internal/cli/collab"
	"connie/internal/ipc"
	"connie/internal/serverapi"
	"connie/skills"
)

func TestCLIProcess(t *testing.T) {
	if os.Getenv("CONNIE_CLI_TEST_PROCESS") == "1" {
		args := os.Args[slices.Index(os.Args, "--")+1:]
		os.Exit(Run(args))
	}
}

func cliProcess(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestCLIProcess$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), "CONNIE_CLI_TEST_PROCESS=1")
	return cmd
}

func TestInstanceUtilityEntrypoints(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.json")
	if err := os.WriteFile(path, []byte(`{"collab_credentials":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range [][]string{nil, {"server"}, {"server", "run"}} {
		command := append(prefix, "--check-config")
		if got := Run(append(command, path)); got != 0 {
			t.Errorf("%v: valid config returned %d", command, got)
		}
		if got := Run(append(command, path+".missing")); got != 3 {
			t.Errorf("%v: missing config returned %d", command, got)
		}
		if got := Run(command); got != 1 {
			t.Errorf("%v: missing argument returned %d", command, got)
		}
	}
}

func TestSkillShowOffline(t *testing.T) {
	home := filepath.Join(t.TempDir(), "uninitialized")
	t.Setenv("CONNIE_HOME", home)
	guide, err := cliProcess(t, "skill", "show").Output()
	if err != nil || string(guide) != string(skills.Collab) || strings.Contains(string(guide), "connie approvals approve") {
		t.Fatalf("unexpected default guide: %v", err)
	}
	for name, command := range map[string]string{
		"router": "connie collab log", "worker": "connie attach", "instance": "connie doctor",
	} {
		if !strings.Contains(string(guide), "connie skill show --reference "+name) {
			t.Fatalf("guide does not link to %s", name)
		}
		raw, err := cliProcess(t, "skill", "show", "--reference", name, "--json").Output()
		var doc struct{ Skill, Content string }
		if err != nil || json.Unmarshal(raw, &doc) != nil || doc.Skill != "collab" ||
			!strings.Contains(doc.Content, command) || (name != "instance" && strings.Contains(doc.Content, "connie approvals approve")) {
			t.Fatalf("unexpected reference %s: %v, %s", name, err, raw)
		}
	}
	for _, name := range []string{"unknown", "../SKILL", "../../../internal/daemon/prompt/router"} {
		err := cliProcess(t, "skill", "show", "--reference", name).Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 {
			t.Fatalf("reference %q: expected invalid options, got %v", name, err)
		}
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("skill show should not initialize a home: %v", err)
	}
}

func TestLogsFollowIncludesTextDiagnostics(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "logs")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const record = `{"time":"2026-11-27T08:00:00Z","level":"WARN","component":"server","event":"process.failed","operation":"start","stage":"execute","result":"failed","reason":"listen","elapsed_ms":42}`
	if err := os.WriteFile(filepath.Join(dir, "server.log"), []byte(record+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := cliProcess(t, "logs", "--follow")
	cmd.Env = append(cmd.Env, "CONNIE_HOME="+home)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stdout)
	gotLine := lines.Scan()
	signalErr := cmd.Process.Signal(syscall.SIGTERM)
	waitErr := cmd.Wait()
	if !gotLine || signalErr != nil || waitErr != nil {
		t.Fatalf("follow failed: read=%v signal=%v wait=%v", gotLine, signalErr, waitErr)
	}

	snapshot := cliProcess(t, "logs")
	snapshot.Env = append(snapshot.Env, "CONNIE_HOME="+home)
	output, err := snapshot.CombinedOutput()
	if err != nil || string(output) != "logs logs\n"+lines.Text()+"\n" {
		t.Fatalf("snapshot = %q (%v), follow = %q", output, err, lines.Text())
	}
	var got, want map[string]any
	if err := json.Unmarshal(lines.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(record), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("follow diagnostics = %v, want %v", got, want)
	}
}

func TestServerLogsIncludeIMProvider(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "logs")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.log"), []byte(`{"event":"im.connected","provider":"feishu"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := cliProcess(t, "logs", "--component", "server")
	cmd.Env = append(cmd.Env, "CONNIE_HOME="+home)
	if output, err := cmd.CombinedOutput(); err != nil || string(output) != "logs logs\n{\"component\":\"server\",\"event\":\"im.connected\",\"provider\":\"feishu\"}\n" {
		t.Fatalf("Server logs = %q (%v)", output, err)
	}
}

// Exercise the same parser and role selection as Run while intercepting HTTP requests.
func runCollab(ctx context.Context, home, name string, args []string, newClient func(origin string) (*serverapi.HTTP, error)) (map[string]any, error) {
	root, sub, grouped := strings.Cut(name, " ")
	if grouped {
		args = append([]string{sub}, args...)
	}
	cmd, err := parseCommand(invocation{Root: root, Home: home, JSON: slices.Contains(args, "--json")}, args)
	if err != nil {
		return nil, err
	}
	return collab.Execute(ctx, cmd.collabRequest(), newClient)
}

func TestCollabLogPagination(t *testing.T) {
	requested := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested <- r.URL.RequestURI()
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(server.Close)
	t.Setenv("CONNIE_SERVER", server.URL)
	t.Setenv("CONNIE_ROUTER_TOKEN", "router-token")
	t.Setenv("CONNIE_SPACE_ID", "test-space")
	t.Setenv("CONNIE_SESSION", "")

	home := t.TempDir()
	for _, tc := range []struct {
		args  []string
		query string
	}{
		{nil, ""},
		{[]string{"--after", "42"}, "?after=42&limit=12"},
		{[]string{"--after", "42", "--limit", "1"}, "?after=42&limit=1"},
		{[]string{"--limit", "7"}, "?limit=7"},
	} {
		if _, err := runCollab(t.Context(), home, "collab log", tc.args, serverapi.New); err != nil {
			t.Fatal(err)
		}
		if got, want := <-requested, "/v1/collab/spaces/test-space/log"+tc.query; got != want {
			t.Fatalf("request was %q, expected %q", got, want)
		}
	}
	for _, args := range [][]string{{"--after", "-1"}, {"--limit", "0"}, {"--limit", "101"}} {
		if _, err := runCollab(t.Context(), home, "collab log", args, serverapi.New); !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("invalid options accepted: %v, %v", args, err)
		}
	}
}

func TestManagedRouterCLIOverPrivateSocket(t *testing.T) {
	shortDir, err := os.MkdirTemp("/tmp", "connie-router-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortDir) })
	dir, err := filepath.EvalSymlinks(shortDir)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "d.sock")
	key := strings.Repeat("a", 32)
	user := strings.Repeat("b", 32)
	requests := make(chan ipc.RouterRequest, 2)
	server, listener, err := ipc.ListenWithAgents(socket, user,
		func(ctx context.Context, raw json.RawMessage) (any, int) {
			return map[string]bool{"control": true}, http.StatusOK
		},
		func(ctx context.Context, provided string, request ipc.RouterRequest) (any, int) {
			if provided != key {
				return map[string]string{"code": "unauthorized"}, http.StatusForbidden
			}
			requests <- request
			return map[string]string{"state": "ok"}, http.StatusOK
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()

	t.Setenv(ipc.RouterSocketEnv, socket)
	t.Setenv(ipc.RouterKeyEnv, key)
	t.Setenv("CONNIE_ROUTER_TOKEN", "")
	t.Setenv("CONNIE_SERVER", "https://unused.invalid")
	t.Setenv("CONNIE_SPACE_ID", "project")
	t.Setenv("CONNIE_SESSION", "")
	base := "/v1/collab/spaces/project"
	for _, tc := range []struct {
		name string
		args []string
		path string
	}{
		{"inbox", []string{"--item", "msg"}, base + "/inbox/msg"},
		{"dispatch", []string{"--worker", "member", "--instruction", "review"}, base + "/tasks"},
		{"worker spawn", []string{"--role", "reviewer", "--cwd", dir, "--tool", "codex", "--reason", "review"}, base + "/spawns"},
		{"send", []string{"--target", "user", "--text", "hello", "--request-id", "send-once"}, base + "/user/messages"},
		{"send", []string{"--target", "member", "--text", "hello", "--request-id", "send-once"}, base + "/workers/member/messages"},
	} {
		got, err := runCollab(t.Context(), dir, tc.name, tc.args, serverapi.New)
		if err != nil || got["state"] != "ok" {
			t.Fatalf("%s did not use the managed socket: %v, %v", tc.name, got, err)
		}
		request := <-requests
		if request.Path != tc.path {
			t.Fatalf("%s went to %s", tc.name, request.Path)
		}
		if tc.name == "send" {
			var payload map[string]string
			if request.Method != http.MethodPost || json.Unmarshal(request.Body, &payload) != nil ||
				payload["request_id"] != "send-once" || payload["text"] != "hello" {
				t.Fatal("CLI relay changed the send")
			}
		}
	}
	var fault *ipc.ResponseError
	if err := ipc.Call(t.Context(), socket, key, map[string]string{"op": "shutdown"}, nil); !errors.As(err, &fault) || fault.Status != http.StatusForbidden {
		t.Fatalf("Router key could use the user control endpoint: %v", err)
	}
	if err := ipc.CallRouter(t.Context(), socket, user, ipc.RouterRequest{Method: http.MethodGet, Path: base}, nil); !errors.As(err, &fault) || fault.Status != http.StatusForbidden {
		t.Fatalf("user token could use the Router endpoint: %v", err)
	}
}

func TestControlledCLIConsumesInboxOverPrivateSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "connie-worker-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(resolved, "d.sock")
	key := strings.Repeat("a", 32)
	user := strings.Repeat("b", 32)
	requests := make(chan ipc.SessionRequest, 8)
	server, listener, err := ipc.ListenWithAgents(socket, user,
		func(ctx context.Context, raw json.RawMessage) (any, int) {
			t.Error("unexpected local control operation")
			return nil, 403
		},
		nil, func(ctx context.Context, provided string, r ipc.SessionRequest) (any, int) {
			if provided != key {
				return nil, 403
			}
			requests <- r
			return map[string]any{"data": map[string]string{"work_id": "note", "text": "message"}}, 200
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	t.Setenv(ipc.WorkerSocketEnv, socket)
	t.Setenv(ipc.WorkerKeyEnv, key)
	t.Setenv(ipc.RouterSocketEnv, "")
	t.Setenv(ipc.RouterKeyEnv, "")
	cmd := collab.Request{Name: "inbox", Role: "worker", Options: map[string]string{"item": "note"}}
	if err := collab.ConsumeInbox(t.Context(), cmd, serverapi.New, func(out map[string]any) error { return io.ErrClosedPipe }); !errors.Is(err, io.ErrClosedPipe) || len(requests) != 1 || (<-requests).Item != "note" {
		t.Fatalf("failed output should not acknowledge: %v", err)
	}
	if err := collab.ConsumeInbox(t.Context(), cmd, serverapi.New, func(out map[string]any) error { return nil }); err != nil || len(requests) != 2 || (<-requests).Item != "note" || (<-requests).Ack != "note" {
		t.Fatalf("incomplete read/ack: %v", err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"send", []string{"--target", "router", "--text", "hello"}},
		{"report", []string{"result", "--summary", "done"}},
		{"context", nil},
	} {
		if _, err := runCollab(t.Context(), dir, tc.name, tc.args, serverapi.New); err != nil || len(requests) != 1 || (<-requests).Operation != tc.name {
			t.Fatalf("controlled %s: %v", tc.name, err)
		}
	}
	if _, err := runCollab(t.Context(), dir, "space view", nil, serverapi.New); err == nil {
		t.Fatal("worker used router command")
	}
	if err := ipc.Call(t.Context(), socket, key, map[string]string{"op": "shutdown"}, nil); err == nil {
		t.Fatal("worker used user control endpoint")
	}
	if _, err := ipc.CallWorker(t.Context(), socket, user, ipc.SessionRequest{Operation: "inbox"}); err == nil {
		t.Fatal("user token used as worker key")
	}
}

func TestSendCLISelectsConversationRoute(t *testing.T) {
	type exchange struct {
		path, token string
		body        map[string]any
	}
	var calls []exchange
	newClient := func(origin string) (*serverapi.HTTP, error) {
		return serverapi.NewWithClient(origin, &http.Client{Transport: sendTestTransport(func(r *http.Request) (*http.Response, error) {
			var body map[string]any
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			calls = append(calls, exchange{r.URL.Path, r.Header.Get("Authorization"), body})
			return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(`{"work_id":"sent"}`))}, nil
		})}), nil
	}
	t.Setenv("CONNIE_SERVER", "http://connie.test")
	t.Setenv("CONNIE_SPACE_ID", "fallback")
	t.Setenv("CONNIE_SESSION", "")
	t.Setenv("CONNIE_SESSION_ID", "")
	t.Setenv("CONNIE_ROUTER_SOCKET", "")
	t.Setenv("CONNIE_ROUTER_SESSION", "")
	home := t.TempDir()
	var generated string
	for _, tc := range []struct {
		name                      string
		worker, router            bool
		args                      []string
		path, token, ref, request string
	}{
		{"worker default", true, false, []string{"hello"}, "router/messages", "worker-token", "", ""},
		{"worker default again", true, false, []string{"hello"}, "router/messages", "worker-token", "", ""},
		{"worker explicit", true, false, []string{"--target", "router", "--text", "hello"}, "router/messages", "worker-token", "", ""},
		{"dual worker", true, true, []string{"--target", "router", "--text", "hello", "--reply-to", "upstream", "--request-id", "provided"}, "router/messages", "worker-token", "upstream", "provided"},
		{"dual worker retry", true, true, []string{"--target", "router", "--text", "hello", "--reply-to", "upstream", "--request-id", "provided"}, "router/messages", "worker-token", "upstream", "provided"},
		{"dual router", true, true, []string{"--target", "member", "--reply-to", "upstream", "hello"}, "workers/member/messages", "router-token", "upstream", ""},
		{"router update", false, true, []string{"--target", "user", "--request-id", "notice", "hello"}, "user/messages", "router-token", "", "notice"},
		{"router explicit", false, true, []string{"--target", "member", "--text", "hello"}, "workers/member/messages", "router-token", "", ""},
		{"router missing target with reference", false, true, []string{"--reply-to", "upstream", "hello"}, "", "", "", ""},
		{"dual missing target", true, true, []string{"hello"}, "", "", "", ""},
		{"worker to worker", true, false, []string{"--target", "member", "hello"}, "", "", "", ""},
		{"router to router", false, true, []string{"--target", "router", "hello"}, "", "", "", ""},
		{"private without binding", true, true, []string{"--target", "user", "--reply-to", "private", "hello"}, "", "", "", ""},
		{"private without item", true, false, []string{"--target", "user", "hello"}, "", "", "", ""},
		{"no identity", false, false, []string{"hello"}, "", "", "", ""},
		{"explicit target without identity", false, false, []string{"--target", "member", "hello"}, "", "", "", ""},
		{"session target", false, true, []string{"--target", "cs_example", "hello"}, "", "", "", ""},
		{"invalid target", false, true, []string{"--target", "member/other", "hello"}, "", "", "", ""},
		{"long target", false, true, []string{"--target", strings.Repeat("a", 101), "hello"}, "", "", "", ""},
		{"old worker", true, true, []string{"--worker", "member", "hello"}, "", "", "", ""},
		{"old session", true, false, []string{"--session", "session", "hello"}, "", "", "", ""},
		{"old from", true, true, []string{"--from", "space", "--target", "member", "hello"}, "", "", "", ""},
		{"mixed body", true, false, []string{"--text", "hello", "hello"}, "", "", "", ""},
		{"missing body", true, false, nil, "", "", "", ""},
		{"extra body", true, false, []string{"hello", "world"}, "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CONNIE_WORKER_TOKEN", "")
			t.Setenv("CONNIE_ROUTER_TOKEN", "")
			if tc.worker {
				t.Setenv("CONNIE_WORKER_TOKEN", "worker-token")
			}
			if tc.router {
				t.Setenv("CONNIE_ROUTER_TOKEN", "router-token")
			}
			before := len(calls)
			args := append([]string{"--space", "space", "--json"}, tc.args...)
			out, err := runCollab(t.Context(), home, "send", args, newClient)
			if tc.path == "" {
				if !errors.Is(err, flag.ErrHelp) || len(calls) != before {
					t.Fatalf("expected invalid options without a request, got %v, %v", out, err)
				}
				return
			}
			if err != nil || out["work_id"] != "sent" || len(calls) != before+1 {
				t.Fatalf("send %v: %v, %v", args, out, err)
			}
			got := calls[before]
			_, hasFrom := got.body["from"]
			ref, _ := got.body["item_id"].(string)
			request, _ := got.body["request_id"].(string)
			if got.path != "/v1/collab/spaces/space/"+tc.path || got.token != "Bearer "+tc.token || got.body["text"] != "hello" ||
				hasFrom || ref != tc.ref || request == "" || tc.request != "" && request != tc.request {
				t.Fatal(got)
			}
			if tc.request == "" {
				if request == generated {
					t.Fatalf("send reused generated request ID %q", request)
				}
				generated = request
			}
		})
	}
}

func TestSendCLIOptionErrors(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		reason string
	}{
		{[]string{"--json", "ask-router", "hello"}, "unknown_command"},
		{[]string{"send", "--session", "cs_example", "hello", "--json"}, "invalid_options"},
		{[]string{"--json", "send", "--target", "cs_example", "hello"}, "invalid_options"},
	} {
		raw, err := cliProcess(t, tc.args...).CombinedOutput()
		var exit *exec.ExitError
		var out struct{ Errors []string }
		if !errors.As(err, &exit) || exit.ExitCode() != 2 ||
			json.Unmarshal(raw, &out) != nil || !slices.Equal(out.Errors, []string{tc.reason}) {
			t.Fatalf("%v: %s (%v)", tc.args, raw, err)
		}
	}
}

type sendTestTransport func(r *http.Request) (*http.Response, error)

func (f sendTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCLIOutputAndExitCode(t *testing.T) {
	for _, tc := range []struct {
		args          []string
		code          int
		state, reason string
	}{
		{[]string{"status", "--json"}, 6, "stopped", ""},
		{[]string{"--json", "doctor"}, 0, "ready", ""},
		{[]string{"daemon", "run", "--socket", "/invalid/control.sock", "--json"}, 2, "error", "invalid_socket"},
		{[]string{"--json", "daemon", "run"}, 3, "error", "server_unavailable"},
		{[]string{"--json", "stop", "--component", "unknown"}, 2, "error", "invalid_options"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Setenv("CONNIE_HOME", filepath.Join(t.TempDir(), "uninitialized"))
			data, err := cliProcess(t, tc.args...).CombinedOutput()
			var exit *exec.ExitError
			if tc.code == 0 && err != nil || tc.code != 0 && (!errors.As(err, &exit) || exit.ExitCode() != tc.code) {
				t.Fatalf("exit = %v, want %d; output = %s", err, tc.code, data)
			}
			var got struct {
				Schema         int `json:"schema_version"`
				Command, State string
				Errors         []string
			}
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("expected one JSON result: %s (%v)", data, err)
			}
			var reasons []string
			if tc.reason != "" {
				reasons = []string{tc.reason}
			}
			if got.Schema != 1 || got.Command != normalizeJSON(tc.args)[0] || got.State != tc.state || !slices.Equal(got.Errors, reasons) {
				t.Fatalf("unexpected result: %s", data)
			}
		})
	}
}
