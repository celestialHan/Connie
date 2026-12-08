package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"connie/internal/pkg/slogx"
)

func TestLifecycleWithoutNode(t *testing.T) { testLifecycle(t, true) }

func TestWorkerMessageThroughRouterCLI(t *testing.T) { testLifecycle(t, false) }

func testLifecycle(t *testing.T, mock bool) {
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
	build := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-trimpath", "-o", binary, "./cmd/connie")
	build.Dir = "../.."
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
	workspace := filepath.Join(home, "data", "workspace")
	created := run("collab", "start", "--session", "cs_test-session", "--cwd", workspace, "--project-name", "integration test")
	if created["state"] != "attached" || created["attach_mode"] != "cooperative" {
		t.Fatal(created)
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
 "app-server --listen") exec %s -test.run=^TestSyntheticRouterCLIProcess$ -- "$@";;
 *) exit 2;;
esac
`, quoted)
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSyntheticRouterCLIProcess(t *testing.T) {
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
			if _, instructions, found := strings.Cut(text, "Read the message item with connie inbox"); found {
				_, rest, _ := strings.Cut(instructions, " --item ")
				letter, _, _ := strings.Cut(rest, " ")
				if !shell || letter == "" || os.Getenv("CONNIE_SPACE_ID") == "" || os.Getenv("CONNIE_HOME") != "" ||
					os.Getenv("CONNIE_USER_TOKEN") != "" || os.Getenv("CONNIE_ROUTER_TOKEN") != "" ||
					!filepath.IsAbs(os.Getenv("CONNIE_ROUTER_SOCKET")) || len(os.Getenv("CONNIE_ROUTER_SESSION")) != 32 {
					os.Exit(3)
				}
				space := os.Getenv("CONNIE_SPACE_ID")
				if !strings.HasPrefix(text, "This is a Connie collaboration message from space "+space+". ") ||
					!strings.Contains(instructions, "connie inbox --space "+space+" --ack "+letter+" --json") ||
					!strings.Contains(instructions, "connie send --space "+space+" --target ") {
					os.Exit(4)
				}
				raw, err := exec.Command("connie", "inbox", "--item", letter, "--json").Output()
				var item struct {
					Kind string
					Data struct {
						Text       string
						Worker     string `json:"worker_id"`
						SenderRole string `json:"sender_role"`
					}
				}
				if err != nil || json.Unmarshal(raw, &item) != nil || item.Kind != "message" || item.Data.Worker == "" || item.Data.SenderRole != "worker" ||
					item.Data.Text == "" || !strings.Contains(text, item.Data.Text) {
					os.Exit(4)
				}
				if err := exec.Command("connie", "inbox", "--ack", letter, "--json").Run(); err != nil {
					os.Exit(4)
				}
				if err := exec.Command("connie", "send", "--target", item.Data.Worker, "--reply-to", letter, "--text", "Use the workspace.", "--json").Run(); err != nil {
					os.Exit(4)
				}
			}
			if encoder.Encode(map[string]any{"id": frame.ID, "result": map[string]any{"turn": map[string]string{"id": turnID}}}) != nil ||
				encoder.Encode(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "fixture-thread", "turn": map[string]string{"id": turnID, "status": "completed"}}}) != nil {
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
