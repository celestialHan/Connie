package main_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"connie/internal/infra/slogx"
)

func TestIntegrationLifecycleWithoutNode(t *testing.T) { testLifecycle(t, "mock") }

func TestIntegrationWorkerMessageThroughRouterCLI(t *testing.T) { testLifecycle(t, "worker") }

func TestIntegrationWorkbenchFirstMessage(t *testing.T) { testLifecycle(t, "workbench") }

func TestIntegrationWorkbenchSessionRestart(t *testing.T) { testLifecycle(t, "signed") }

func testLifecycle(t *testing.T, scenario string) {
	mock := scenario == "mock"
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skipf("TCP loopback is unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	dir, err := os.MkdirTemp("/tmp", "connie-go-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "connie")
	build := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-trimpath", "-o", binary, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOPROXY=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	home := filepath.Join(dir, "home")
	var codexEnv []string
	options := []string{"up", "--port", port, "--no-open"}
	mode := "real"
	if mock {
		mode = "mock"
		options = append(options, "--mock")
	} else {
		codexEnv = []string{"CONNIE_CODEX_BIN=" + installRouterFixture(t, dir)}
	}
	run := func(args ...string) map[string]any {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, append(args, "--json")...)
		cmd.Dir = dir
		cmd.Env = append([]string{"HOME=" + dir, "CONNIE_HOME=" + home, "PATH=/usr/bin:/bin"}, codexEnv...)
		if args[0] == "send" {
			cmd.Env = append(cmd.Env, "CONNIE_SESSION_ID=cs_test-session")
		}
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, data)
		}
		var result map[string]any
		if err = json.Unmarshal(data, &result); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return result
	}
	defer func() {
		if t.Failed() {
			logLifecycleDiagnostics(t, home)
		}
		cmd := exec.Command(binary, "stop")
		cmd.Env = []string{"CONNIE_HOME=" + home, "PATH=" + dir}
		_ = cmd.Run()
	}()
	t.Log("Starting the Server and Daemon")
	start := run(options...)
	if start["runtime"] != "go" || start["host_mode"] != mode || start["state"] != "running" {
		t.Fatal(start)
	}
	t.Log("Running up again to check that the running instance is reused")
	second := run(options...)
	if second["server_pid"] != start["server_pid"] || second["daemon_pid"] != start["daemon_pid"] {
		t.Fatal(second)
	}
	if got := run("login"); got["state"] != "authenticated" {
		t.Fatal(got)
	}
	if scenario == "workbench" || scenario == "signed" {
		var session string
		restart := func() {
			run("stop")
			run(options...)
		}
		if scenario == "signed" {
			run("stop")
			session = seedWorkbenchSession(t, home)
			run(options...)
		}
		verifyFirstReply(t, port, session, restart, func() { run("daemon", "stop") })
		return
	}
	workspace := filepath.Join(home, "data", "workspace")
	created := run("collab", "start", "--session", "cs_test-session", "--cwd", workspace, "--project-name", "integration test")
	guide, _ := created["collaboration_instructions"].(string)
	if created["state"] != "attached" || created["attach_mode"] != "cooperative" || !strings.Contains(guide, "connie skill show") {
		t.Fatal(created)
	}
	if skill := run("skill", "show"); skill["skill"] != "collab" || !strings.Contains(skill["content"].(string), "connie claim") {
		t.Fatal("missing bundled collaboration guide")
	}
	if inbox := run("inbox", "--session", "cs_test-session"); inbox["cursor"] == nil || inbox["items"] == nil {
		t.Fatal(inbox)
	}
	if !mock {
		verifyWorkerMessage(t, run)
		if got := run("stop"); got["state"] != "stopped" {
			t.Fatal(got)
		}
		return
	}
	run("stop", "--component", "server")
	t.Log("Restarting the Server while leaving the Daemon running")
	after := run(options...)
	if after["server_pid"] == start["server_pid"] || after["daemon_pid"] != start["daemon_pid"] {
		t.Fatal(after)
	}
	if inbox := run("inbox", "--session", "cs_test-session"); inbox["cursor"] == nil || inbox["items"] == nil {
		t.Fatal(inbox)
	}
	if got := run("detach", "--session", "cs_test-session"); got["state"] != "detached" {
		t.Fatal(got)
	}
	if got := run("doctor"); got["runtime"] != "go" {
		t.Fatal(got)
	}
	if got := run("logs", "--component", "all"); got["entries"] == nil {
		t.Fatal(got)
	}
	if got := run("stop"); got["state"] != "stopped" {
		t.Fatal(got)
	}
}

// Emulate the private state persisted after Google verification. No external
// provider or real credentials are involved in this isolated installation.
func seedWorkbenchSession(t *testing.T, home string) string {
	t.Helper()
	const client = "test.apps.googleusercontent.com"
	const owner = "fixture"
	session := strings.Repeat("a", 32) + strings.Repeat("b", 32)
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte(client+"\x00"+owner+"\x00")))
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(session)))
	for name, data := range map[string]any{
		"google.json":             map[string]string{"client_id": client, "owner_sub": owner},
		"workbench-sessions.json": map[string]any{"scope": scope, "sessions": map[string]time.Time{key: time.Now().Add(time.Hour)}},
	} {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "config", name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return session
}

func verifyFirstReply(t *testing.T, port, session string, restart, stopDaemon func()) {
	t.Helper()
	origin := "http://127.0.0.1:" + port
	signed := false
	call := func(path, body string, want int) map[string]any {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		target := "/v1/collab/workbench" + path
		if path == "/workbench/session" {
			target = path
		}
		req, err := http.NewRequestWithContext(t.Context(), method, origin+target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if signed {
			req.Header.Set("X-Connie-Session", session[:32])
			req.AddCookie(&http.Cookie{Name: "connie_session_" + port, Value: session[32:]})
		}
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		res, err := (&http.Client{Timeout: 4 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var result map[string]any
		if err := json.NewDecoder(res.Body).Decode(&result); err != nil || res.StatusCode != want {
			t.Fatalf("%s: HTTP %d %v %v", path, res.StatusCode, result, err)
		}
		return result
	}
	if session != "" {
		call("/spaces", "", 401)
		for _, action := range []string{"codex_settings", "codex_scan", "codex_history", "codex_save"} {
			call("/workbench/session", `{"action":"`+action+`"}`, 401)
		}
		signed = true
		settings := call("/workbench/session", `{"action":"codex_settings"}`, 200)
		router, _ := settings["router"].(map[string]any)
		if router["cli"] != true || router["authenticated"] != true || router["recovery"] != "unverified" {
			t.Fatal("invalid discovery status")
		}
		call("/workbench/session", `{"action":"codex_save","settings":{"worker":{"auth":true}}}`, 409)
		policy, _ := json.Marshal(settings["policy"])
		save := func(rev string, status int) {
			t.Helper()
			call("/workbench/session", `{"action":"codex_save","revision":"`+rev+`","settings":`+string(policy)+`}`, status)
		}
		save("", 409)
		save("outdated", 409)
		save(settings["revision"].(string), 200)
		if call("/workbench/session", `{"action":"renew"}`, 200)["authenticated"] != true {
			t.Fatal("renewal failed")
		}
		restart()
	}
	project := call("/spaces", `{"request_id":"new","name":"chat"}`, 201)
	path := "/spaces/" + project["project_id"].(string)
	msg := call(path+"/messages", `{"request_id":"first","text":"Check the first reply."}`, 202)
	id, _ := msg["message_id"].(string)
	if id == "" {
		t.Fatal(msg)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		log := call(path+"/log?after=0", "", 200)
		for _, row := range log["items"].([]any) {
			item := row.(map[string]any)
			data := item["data"].(map[string]any)
			if item["kind"] == "reply" && data["router_intro"] != true && data["item_id"] == id && data["text"] == "First reply received." {
				if signed {
					stopDaemon()
					if call("/workbench/session", `{"action":"status"}`, 200)["authenticated"] != true {
						t.Fatal("stopping Daemon lost Server session")
					}
					call("/workbench/session", `{"action":"codex_settings"}`, 503)
					call("/workbench/session", `{"action":"logout"}`, 200)
					call("/spaces", "", 401)
					restart()
					call("/spaces", "", 401)
				}
				return
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatal("Router final answer did not reach the first Workbench message")
}

func logLifecycleDiagnostics(t *testing.T, home string) {
	t.Helper()
	entries, err := slogx.ReadLogs(t.Context(), home, "all", 30, false, nil)
	if err != nil {
		t.Logf("Cannot read test Server and Daemon logs: %v", err)
		return
	}
	t.Logf("Test Server and Daemon logs (%d recent entries):", len(entries))
	for _, entry := range entries {
		t.Log(entry)
	}
}

func verifyWorkerMessage(t *testing.T, run func(args ...string) map[string]any) {
	t.Helper()
	const session = "cs_test-session"
	letter := run("send", "--text", "Which directory?")
	letterID, ok := letter["work_id"].(string)
	if !ok || letterID == "" || letter["kind"] != "message" || letter["sender_role"] != "worker" {
		t.Fatal(letter)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		inbox := run("inbox", "--session", session)
		for _, row := range inbox["items"].([]any) {
			item := row.(map[string]any)
			data := item["data"].(map[string]any)
			if item["kind"] != "message" || data["item_id"] != letterID {
				continue
			}
			if data["text"] != "Use the workspace." || data["sender_role"] != "router" || data["from"] != letter["space_id"] {
				t.Fatalf("unexpected answer: %v", data)
			}
			ack := run("inbox", "--session", session, "--ack", data["work_id"].(string))
			if ack["state"] != "read" {
				t.Fatal(ack)
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("Router CLI answer did not reach the Worker inbox")
}

func installRouterFixture(t *testing.T, dir string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quoted := "'" + strings.ReplaceAll(exe, "'", "'\\''") + "'"
	path := filepath.Join(dir, "codex")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
 "--version ") echo "codex-cli 0.171.0";;
 "login status") echo "Logged in";;
 "app-server --help") echo "--listen";;
 "app-server --listen") exec %s -test.run=^TestIntegrationSyntheticRouterCLIProcess$ -- "$@";;
 *) exit 2;;
esac
`, quoted)
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestIntegrationSyntheticRouterCLIProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" || os.Args[3] != "app-server" {
		return
	}
	home := os.Getenv("CODEX_HOME")
	shell := slices.Contains(os.Args, "features.shell_tool=true")
	var shellHome string
	for _, arg := range os.Args {
		if value, found := strings.CutPrefix(arg, "shell_environment_policy.set.HOME="); found {
			if json.Unmarshal([]byte(value), &shellHome) != nil {
				os.Exit(8)
			}
		}
	}
	if shell != filepath.IsAbs(shellHome) {
		os.Exit(8)
	}
	approval := "never"
	if shell && !slices.Contains(os.Args, "features.skills=false") {
		approval = "on-request"
	}
	sandboxMode := "read-only"
	sandbox := map[string]any{"type": "readOnly", "networkAccess": false}
	if shell {
		sandboxMode = "workspace-write"
		sandbox = map[string]any{"type": "workspaceWrite", "networkAccess": true,
			"writableRoots": []string{}, "excludeTmpdirEnvVar": true, "excludeSlashTmp": true}
		if !slices.Contains(os.Args, "sandbox_workspace_write.network_access=true") {
			os.Exit(8)
		}
	}
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	turns := 0
	for scanner.Scan() {
		var frame struct {
			ID     json.RawMessage
			Method string
			Params struct {
				CWD   string
				Input []struct{ Text string }
			}
		}
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			os.Exit(2)
		}
		var result any
		switch frame.Method {
		case "initialize":
			result = map[string]any{"userAgent": "connie/0.171.0 fixture", "codexHome": home}
		case "initialized":
			continue
		case "config/read":
			result = map[string]any{"config": map[string]any{
				"approval_policy": approval, "approvals_reviewer": "user", "sandbox_mode": sandboxMode, "web_search": "disabled",
				"features":                 map[string]bool{"shell_tool": shell, "unified_exec": false, "hooks": false, "apps": false},
				"shell_environment_policy": map[string]any{"set": map[string]string{"HOME": shellHome}},
			}}
		case "thread/start":
			result = map[string]any{"thread": map[string]string{"id": "fixture-thread"}, "cwd": frame.Params.CWD,
				"approvalPolicy": approval, "sandbox": sandbox, "runtimeWorkspaceRoots": []string{frame.Params.CWD}}
		case "turn/start":
			turns++
			turnID := "fixture-turn-" + strconv.Itoa(turns)
			text := frame.Params.Input[0].Text
			var message string
			instructions, _, _ := strings.Cut(text, "\n")
			if _, rest, found := strings.Cut(instructions, " kind=message item="); found {
				letter, _, _ := strings.Cut(rest, " ")
				if !shell || letter == "" || os.Getenv("CONNIE_SPACE_ID") == "" || os.Getenv("CONNIE_HOME") != "" ||
					os.Getenv("CONNIE_USER_TOKEN") != "" || os.Getenv("CONNIE_ROUTER_TOKEN") != "" ||
					!filepath.IsAbs(os.Getenv("CONNIE_ROUTER_SOCKET")) || len(os.Getenv("CONNIE_ROUTER_SESSION")) != 32 {
					os.Exit(3)
				}
				space := os.Getenv("CONNIE_SPACE_ID")
				pmo := strings.Contains(instructions, "Address your final response to the user.")
				if !strings.HasPrefix(text, "[Connie space="+space+" kind=message ") || strings.Contains(instructions, "--ack") ||
					pmo && !strings.Contains(instructions, "from=user]") ||
					!pmo && !strings.Contains(instructions, "via send") {
					os.Exit(4)
				}
				raw, err := exec.Command("connie", "inbox").Output()
				var page struct {
					Items []struct {
						Kind string
						Data struct {
							ID         string `json:"work_id"`
							Text       string
							Worker     string `json:"worker_id"`
							SenderRole string `json:"sender_role"`
						}
					}
				}
				if err != nil || json.Unmarshal(raw, &page) != nil {
					os.Exit(4)
				}
				var worker string
				for _, item := range page.Items {
					if item.Kind == "message" && item.Data.ID == letter {
						message, worker = item.Data.Text, item.Data.Worker
						if !pmo && (worker == "" || item.Data.SenderRole != "worker" || !strings.Contains(instructions, "from=worker/"+worker+"]")) {
							os.Exit(4)
						}
					}
				}
				if message == "" || strings.Contains(text, message) || !strings.Contains(instructions, "connie inbox") {
					os.Exit(4)
				}
				if !pmo {
					if err := exec.Command("connie", "send", "--target", worker, "--reply-to", letter, "--text", "Use the workspace.", "--json").Run(); err != nil {
						os.Exit(4)
					}
				}
			}
			if encoder.Encode(map[string]any{"id": frame.ID, "result": map[string]any{"turn": map[string]string{"id": turnID}}}) != nil {
				os.Exit(5)
			}
			if message == "Check the first reply." {
				delta := map[string]string{"threadId": "fixture-thread", "turnId": turnID, "itemId": "answer", "delta": "First reply received."}
				if encoder.Encode(map[string]any{"method": "item/agentMessage/delta", "params": delta}) != nil {
					os.Exit(5)
				}
			}
			if encoder.Encode(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "fixture-thread", "turn": map[string]string{"id": turnID, "status": "completed"}}}) != nil {
				os.Exit(5)
			}
			continue
		default:
			os.Exit(6)
		}
		if encoder.Encode(map[string]any{"id": frame.ID, "result": result}) != nil {
			os.Exit(7)
		}
	}
	os.Exit(0)
}
