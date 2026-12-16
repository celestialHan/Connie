package host

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"connie/skills"
)

func TestSyntheticCodexProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" || os.Args[3] != "app-server" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	home := os.Getenv("CODEX_HOME")
	if home == "" || os.Getenv("HOME") != home || os.Getenv("CONNIE_USER_TOKEN") != "" || os.Getenv("CONNIE_HOME") != "" ||
		os.Getenv("CONNIE_ROUTER_TOKEN") != "" {
		os.Exit(9)
	}
	routerSocket, routerKey := os.Getenv("CONNIE_ROUTER_SOCKET"), os.Getenv("CONNIE_ROUTER_SESSION")
	hasRouterAccess := filepath.IsAbs(routerSocket) && len(routerKey) == 32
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
	router := !slices.Contains(os.Args, "features.skills=false")
	approval := "never"
	if router || shell && slices.Contains(os.Args, `approval_policy="on-request"`) {
		approval = "on-request"
	}
	routerInstruction := skills.Guidance(os.Getenv("CONNIE_SPACE_ID"), "Router") + "\n\n" + routerBaseInstruction
	if os.Getenv("CONNIE_SERVER") == "http://127.0.0.1:8080" {
		routerInstruction += "\n\n" + routerCommandApprovalInstruction
	}
	if !slices.Contains(os.Args, "approval_policy="+strconv.Quote(approval)) {
		os.Exit(21)
	}
	sandboxMode := "read-only"
	sandbox := map[string]any{"type": "readOnly", "networkAccess": false}
	if shell {
		sandboxMode = "workspace-write"
		sandbox = map[string]any{"type": "workspaceWrite", "networkAccess": true,
			"writableRoots": []string{}, "excludeTmpdirEnvVar": true, "excludeSlashTmp": true}
		for _, arg := range []string{`sandbox_mode="workspace-write"`, "sandbox_workspace_write.writable_roots=[]",
			"sandbox_workspace_write.network_access=true", "sandbox_workspace_write.exclude_tmpdir_env_var=true",
			"sandbox_workspace_write.exclude_slash_tmp=true"} {
			if !slices.Contains(os.Args, arg) {
				os.Exit(14)
			}
		}
	}
	for scanner.Scan() {
		var frame struct {
			ID     json.RawMessage
			Method string
			Params map[string]any
		}
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			os.Exit(8)
		}
		var result any
		switch frame.Method {
		case "initialize":
			result = map[string]any{"userAgent": "connie/0.171.0-alpha.13.2 fixture", "codexHome": home}
		case "initialized":
			continue
		case "config/read":
			result = map[string]any{"config": map[string]any{"approval_policy": approval, "approvals_reviewer": "user", "sandbox_mode": sandboxMode,
				"web_search": "disabled", "features": map[string]bool{"shell_tool": shell, "unified_exec": false, "hooks": false, "apps": false},
				"shell_environment_policy": map[string]any{"set": map[string]string{"HOME": shellHome}}}}
		case "thread/start":
			environments, hasEnvironments := frame.Params["environments"]
			if frame.Params["sandbox"] != sandboxMode || frame.Params["approvalPolicy"] != approval ||
				shell && (hasEnvironments || !reflect.DeepEqual(frame.Params["runtimeWorkspaceRoots"], []any{frame.Params["cwd"]})) ||
				!shell && !reflect.DeepEqual(environments, []any{}) {
				os.Exit(15)
			}
			workerSpace := ""
			if approval == "on-request" {
				workerSpace = "space"
			}
			instruction := skills.Guidance(workerSpace, "controlled Worker") + "\n\n" + workerBaseInstruction
			wantTools := []string{"ask", "collab", "context", "inbox", "report", "workspace_list"}
			origin, space := os.Getenv("CONNIE_SERVER"), os.Getenv("CONNIE_SPACE_ID")
			if router {
				instruction = routerInstruction
				wantTools = []string{"cancel", "dispatch", "finish", "log", "space", "spawn", "steer", "workers"}
				exe, err := os.Executable()
				first, _, _ := strings.Cut(os.Getenv("PATH"), string(os.PathListSeparator))
				if err != nil || first != filepath.Dir(exe) || slices.Contains(os.Args, "features.skills=false") {
					os.Exit(10)
				}
				if frame.Params["ephemeral"] != true && filepath.Base(home) == "profile" && (origin != "http://127.0.0.1:8080" || space != "space" || !hasRouterAccess) {
					os.Exit(11)
				}
			} else if origin != "" || space != "" || routerSocket != "" || routerKey != "" {
				os.Exit(12)
			} else if approval == "on-request" {
				if !strings.Contains(workerCommandApprovalInstruction, "sandbox_permissions set to require_escalated") {
					os.Exit(24)
				}
				instruction += "\n\n" + workerCommandApprovalInstruction
			}
			instruction += "\n\n" + gitAuthenticationInstruction
			var names []string
			for _, tool := range frame.Params["dynamicTools"].([]any) {
				names = append(names, tool.(map[string]any)["name"].(string))
			}
			slices.Sort(names)
			if frame.Params["ephemeral"] != true && (!reflect.DeepEqual(names, wantTools) || frame.Params["developerInstructions"] != instruction) {
				os.Exit(13)
			}
			cwd, err := os.Getwd()
			if err != nil || frame.Params["cwd"] != cwd {
				os.Exit(5)
			}
			if !router && frame.Params["ephemeral"] != true &&
				(filepath.Base(cwd) == "approved" || filepath.Base(cwd) == "mismatched-thread") != shell {
				os.Exit(19)
			}
			if filepath.Base(cwd) == "mismatched-thread" {
				cwd = filepath.Dir(cwd)
			}
			if filepath.Base(cwd) == "mismatched-network" {
				sandbox["networkAccess"] = !shell
			}
			result = map[string]any{"thread": map[string]string{"id": "native-thread"}, "cwd": cwd,
				"approvalPolicy": approval, "sandbox": sandbox, "runtimeWorkspaceRoots": []string{cwd}}
		case "thread/list":
			cwd, _ := os.Getwd()
			if !router || frame.Params["cwd"] != cwd {
				os.Exit(16)
			}
			data := []map[string]any{{"id": "native-thread", "cwd": cwd, "ephemeral": false}}
			if filepath.Base(cwd) == "ambiguous" {
				data = append(data, map[string]any{"id": "other-thread", "cwd": cwd, "ephemeral": false})
			}
			result = map[string]any{"data": data, "nextCursor": nil}
		case "thread/resume":
			cwd, _ := os.Getwd()
			if frame.Params["threadId"] != "native-thread" || frame.Params["cwd"] != cwd ||
				frame.Params["excludeTurns"] != true || frame.Params["sandbox"] != sandboxMode ||
				frame.Params["approvalPolicy"] != approval ||
				router && (!hasRouterAccess || frame.Params["developerInstructions"] != routerInstruction+"\n\n"+gitAuthenticationInstruction) ||
				shell && !reflect.DeepEqual(frame.Params["runtimeWorkspaceRoots"], []any{cwd}) {
				os.Exit(17)
			}
			result = map[string]any{
				"thread": map[string]any{"id": "native-thread", "cwd": cwd, "status": map[string]string{"type": "idle"}},
				"cwd":    cwd, "approvalPolicy": approval, "sandbox": sandbox, "runtimeWorkspaceRoots": []string{cwd},
			}
		case "turn/start":
			if shell && !router {
				cwd, _ := os.Getwd()
				expected := []any{map[string]any{"environmentId": "local", "cwd": cwd, "runtimeWorkspaceRoots": []any{cwd}}}
				if !reflect.DeepEqual(frame.Params["environments"], expected) {
					os.Exit(20)
				}
			}
			if inputs, _ := frame.Params["input"].([]any); approval == "on-request" && len(inputs) == 1 {
				input, _ := inputs[0].(map[string]any)
				text, _ := input["text"].(string)
				if strings.HasPrefix(text, "synthetic approved command") {
					if !router && strings.Contains(text, "require_escalated") {
						os.Exit(24)
					}
					ask := map[string]any{"id": "approval", "method": "item/commandExecution/requestApproval", "params": map[string]string{
						"threadId": "native-thread", "turnId": "native-turn", "itemId": "command-item",
						"command": "touch /approved/demo", "cwd": "/approved",
					}}
					var response struct {
						ID     string
						Result struct{ Decision string }
					}
					if json.NewEncoder(os.Stdout).Encode(ask) != nil || !scanner.Scan() ||
						json.Unmarshal(scanner.Bytes(), &response) != nil || response.ID != "approval" || response.Result.Decision != "accept" {
						os.Exit(22)
					}
				}
			}
			input, _ := frame.Params["input"].([]any)
			if len(input) > 0 && reflect.DeepEqual(input[0], map[string]any{"type": "text", "text": "synthetic input", "text_elements": []any{}}) {
				if len(input) != 2 {
					os.Exit(18)
				}
				image, _ := input[1].(map[string]any)
				path, _ := image["path"].(string)
				raw, err := os.ReadFile(path)
				if len(image) != 2 || image["type"] != "localImage" || !strings.HasPrefix(path, home+string(os.PathSeparator)) ||
					err != nil || string(raw) != "synthetic PNG bytes" {
					os.Exit(19)
				}
			}
			result = map[string]any{"turn": map[string]string{"id": "native-turn"}}
		case "turn/interrupt":
			if frame.Params["threadId"] != "native-thread" || frame.Params["turnId"] != "native-turn" {
				os.Exit(4)
			}
			result = map[string]any{}
		default:
			os.Exit(7)
		}
		if json.NewEncoder(os.Stdout).Encode(map[string]any{"id": frame.ID, "result": result}) != nil {
			os.Exit(6)
		}
	}
	os.Exit(0)
}

func TestResumeBackgroundWorker(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	picker := filepath.Join(base, "router-home")
	work := filepath.Join(base, "work")
	workerHome := filepath.Join(base, "worker-home")
	for _, dir := range []string{picker, work, workerHome} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	installSyntheticCodex(t, base)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	runtime := New(ctx, picker, work, "app-server", false)
	defer runtime.Close()
	runtime.EnableWorker(workerHome, work)
	spec := Spec{Launch: "launch", Session: "session", Space: "space", CWD: work}
	if _, err := runtime.ResumeWorker(ctx, spec, ""); err != ErrBinding {
		t.Fatalf("worker recovery accepted missing thread ID: %v", err)
	}
	proof, err := runtime.ResumeWorker(ctx, spec, "native-thread")
	if err != nil || proof.Session != spec.Session || proof.Space != spec.Space || proof.Thread != "native-thread" ||
		!proof.Owned || !proof.Verified || proof.Visible || proof.Intervenable || proof.Turn != "" {
		t.Fatalf("resume background Worker: %+v, %v", proof, err)
	}
	if err := runtime.Reserve(ctx, Spec{Session: spec.Session, Task: "queued-task"}); err != nil {
		t.Fatalf("recovered Worker cannot accept a queued task: %v", err)
	}
}

func installSyntheticCodex(t *testing.T, base string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe = "'" + strings.ReplaceAll(exe, "'", "'\\''") + "'"
	fake := filepath.Join(base, "codex")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
 "--version ") echo "codex-cli 0.171.0-alpha.13.2";;
 "login status") echo "Logged in";;
 "app-server --help") echo "--listen";;
 "app-server --listen") exec %s -test.run=^TestSyntheticCodexProcess$ -- "$@";;
 *) exit 2;;
esac
`, exe)
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONNIE_CODEX_BIN", fake)
	t.Setenv("CONNIE_USER_TOKEN", "sentinel-never-forwarded")
}

func TestRealHostVerifiesPolicyAndNativeIdentity(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	isolated, cwd := filepath.Join(base, "profile"), filepath.Join(base, "cwd")
	for _, dir := range []string{isolated, cwd} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	installSyntheticCodex(t, base)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	runtime := New(ctx, isolated, cwd, "app-server", false)
	defer runtime.Close()
	if c := runtime.Probe(); !c.Resume || c.Version != "0.171.0-alpha.13.2" || c.Backend != "app-server" {
		t.Fatalf("probe: %+v", c)
	}
	runtime.ConfigureServerOrigin("http://127.0.0.1:8080")
	routerSocket := filepath.Join(base, "router.sock")
	runtime.ConfigureRouterSocket(routerSocket)
	spec := Spec{Claim: "claim", Session: "session", Space: "space", Credential: "test-router-grant"}
	proof, err := runtime.StartRouter(ctx, spec)
	if err != nil || !proof.Owned || !proof.Verified || proof.Source != "codex_rpc" || proof.Thread != "native-thread" ||
		proof.CWD != filepath.Join(cwd, spec.Session) {
		t.Fatalf("start: %+v, %v", proof, err)
	}
	if err := os.Symlink(base, filepath.Join(cwd, "symlink")); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.StartRouter(ctx, Spec{Claim: "unsafe", Session: "symlink"}); err == nil {
		t.Fatal("Router accepted a symlink working directory")
	}
	mismatch := Spec{Claim: "no-network", Session: "mismatched-network", Space: spec.Space, Credential: spec.Credential}
	if _, err := runtime.StartRouter(ctx, mismatch); err != ErrBinding {
		t.Fatalf("Router accepted a different network policy: %v", err)
	}
	spec.Work, spec.ReplyMessageID = "message", "message"
	approvalHome := filepath.Join(base, "approval-profile")
	if err := os.Mkdir(approvalHome, 0700); err != nil {
		t.Fatal(err)
	}
	approvalRuntime := New(ctx, approvalHome, cwd, "app-server", false)
	defer approvalRuntime.Close()
	approvalRuntime.ConfigureServerOrigin("http://127.0.0.1:8080")
	approvalSpec := spec
	approvalSpec.Claim, approvalSpec.Session, approvalSpec.Space = "approval-claim", "approval-session", "approval-space"
	if _, err := approvalRuntime.StartRouter(ctx, approvalSpec); err != nil {
		t.Fatalf("start approval Router: %v", err)
	}
	type turnStart struct {
		receipt Evidence
		err     error
	}
	started := make(chan turnStart, 1)
	go func(input Spec) {
		receipt, err := approvalRuntime.Input(ctx, input, "synthetic approved command")
		started <- turnStart{receipt, err}
	}(approvalSpec)
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	pending := approvalRuntime.RouterApprovalStatus(approvalSpec.Space).Pending
	for pending == nil {
		select {
		case <-poll.C:
			pending = approvalRuntime.RouterApprovalStatus(approvalSpec.Space).Pending
		case got := <-started:
			t.Fatalf("turn returned before the command was approved: %+v, %v", got.receipt, got.err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for native command approval")
		}
	}
	if pending.Command != "touch /approved/demo" || pending.CWD != "/approved" {
		t.Fatalf("unexpected native command: %q in %q", pending.Command, pending.CWD)
	}
	if state, err := approvalRuntime.resolveRouterApproval(approvalSpec.Space, pending.ID, "approve"); err != nil || state != "approved" {
		t.Fatalf("approval returned %q, %v", state, err)
	}
	got := <-started
	if got.err != nil || got.receipt.Turn != "native-turn" || got.receipt.Work != "message" {
		t.Fatalf("input: %+v, %v", got.receipt, got.err)
	}

	receipt, err := runtime.Input(ctx, spec, "synthetic input", Image{MediaType: "image/png", Bytes: []byte("synthetic PNG bytes")})
	if err != nil || receipt.Turn != "native-turn" || receipt.Work != "message" {
		t.Fatalf("input: %+v, %v", receipt, err)
	}
	runtime.mu.Lock()
	key := runtime.binding[spec.Claim].routerSessionKey
	runtime.mu.Unlock()
	if bound, ok := runtime.RouterShellBinding(key); !ok || bound.Space != spec.Space || bound.Turn != receipt.Turn {
		t.Fatal("Router CLI not scoped to the active turn")
	}
	spec.ReplyMessageID = "other-message"
	if _, err = runtime.Input(ctx, spec, "while busy"); err != ErrBusy {
		t.Fatalf("concurrent turn received: %v", err)
	}
	runtime.Close()
	if _, ok := runtime.RouterShellBinding(key); ok {
		t.Fatal("closed Router kept CLI access")
	}
	if files, err := filepath.Glob(filepath.Join(isolated, "turn-images-*")); err != nil || len(files) != 0 {
		t.Fatalf("turn image files remain after close: %v, %v", files, err)
	}
	if _, err = runtime.Reconcile(ctx, spec); err == nil {
		t.Fatal("closed RPC yielded trusted stopping evidence")
	}
	reopened := New(ctx, isolated, cwd, "app-server", false)
	defer reopened.Close()
	reopened.ConfigureServerOrigin("http://127.0.0.1:8080")
	reopened.ConfigureRouterSocket(routerSocket)
	spec.Claim = "restored"
	recovered, err := reopened.ResumeRouter(ctx, spec, "")
	if err != nil || !recovered.Owned || !recovered.Verified || recovered.Thread != proof.Thread || recovered.Session != proof.Session {
		t.Fatalf("recover legacy Router: %+v, %v", recovered, err)
	}
	if replay, err := reopened.Reconcile(ctx, spec); err != nil || replay.Turn != "" {
		t.Fatalf("recovery started an unexpected turn: %+v, %v", replay, err)
	}
	reopened.mu.Lock()
	resumedKey := reopened.binding[spec.Claim].routerSessionKey
	reopened.mu.Unlock()
	if resumedKey == key || resumedKey == "" {
		t.Fatal("Router resume did not generate a new local key")
	}
	if _, ok := reopened.RouterShellBinding(resumedKey); ok {
		t.Fatal("idle Router was allowed to call the CLI relay")
	}
	if err := os.Mkdir(filepath.Join(cwd, "ambiguous"), 0700); err != nil {
		t.Fatal(err)
	}
	spec.Claim, spec.Session = "second", "ambiguous"
	if _, err := reopened.ResumeRouter(ctx, spec, ""); err != ErrBinding {
		t.Fatalf("ambiguous history should not be adopted: %v", err)
	}
}

func TestUnsafeCodexHomeAndExplicitMock(t *testing.T) {
	base := t.TempDir()
	t.Setenv("HOME", base)
	isolated := filepath.Join(base, "profile")
	if err := os.Mkdir(isolated, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(isolated, filepath.Join(base, ".codex")); err != nil {
		t.Fatal(err)
	}
	if safeHome(isolated) {
		t.Fatal("default profile alias allowed")
	}
	t.Setenv("CONNIE_CODEX_BIN", filepath.Join(base, "missing"))
	real := New(t.Context(), isolated, base, "app-server", false)
	if cap := real.Probe(); cap.Resume || cap.State != "degraded" || cap.Backend == "mock" {
		t.Fatal(cap)
	}
	mock := New(t.Context(), isolated, base, "app-server", true)
	defer mock.Close()
	if proof, err := mock.StartRouter(t.Context(), Spec{Claim: "claim", Session: "session"}); err != nil || proof.Source != "explicit_mock" {
		t.Fatalf("%+v, %v", proof, err)
	}
}

func TestWorkerLaunchUsesApprovedCWDAndCleansBindings(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	routerWork := filepath.Join(base, "router-work")
	approved := filepath.Join(base, "approved")
	mismatched := filepath.Join(base, "mismatched-thread")
	profile := filepath.Join(base, "worker-home")
	for _, path := range []string{routerWork, approved, mismatched, profile} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	installSyntheticCodex(t, base)
	t.Setenv("PATH", base)
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	r := New(t.Context(), profile, routerWork, "app-server", false)
	defer r.Close()
	r.EnableWorker(profile, base)
	worker := r.worker
	if caps := r.Probe(); caps.State != "ready" || !caps.BackgroundSpawn || !caps.BindExisting || !caps.InputBusy || caps.Visible || !caps.Exclusive || !caps.Steer {
		t.Fatalf("background host unavailable: %+v", caps)
	}

	spec := Spec{Launch: "launch", Session: "session", Claim: "claim", CWD: mismatched, ApprovedSpawn: true}
	if _, err := r.Launch(t.Context(), spec); err != ErrBinding {
		t.Fatalf("mismatched native directory accepted: %v", err)
	}
	if _, err := r.Launch(t.Context(), Spec{Launch: "local", Session: "local", CWD: base}); err != nil {
		t.Fatalf("local session launch: %v", err)
	}
	worker.mu.Lock()
	local := worker.binding["local"]
	worker.closeBindingLocked(local)
	worker.mu.Unlock()
	spec.CWD = approved
	proof, err := r.Launch(t.Context(), spec)
	if err != nil || !proof.Verified || !proof.Owned || proof.CWD != approved || proof.Visible || proof.Intervenable {
		t.Fatalf("Worker launch: %+v, %v", proof, err)
	}
	index, err := json.Marshal(map[string]string{"id": proof.Thread, "thread_name": "后台审阅"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "session_index.jsonl"), index, 0600); err != nil {
		t.Fatal(err)
	}
	if attached, secret, err := r.Attachment(spec.Session); err != nil || secret == "" || attached.SessionName != "后台审阅" {
		t.Fatalf("expected the name of the verified native thread, got %q: %v", attached.SessionName, err)
	}
	if err := r.Takeover(t.Context(), spec.Session); err != ErrUnavailable {
		t.Fatalf("background takeover: %v", err)
	}
	task := Spec{Session: spec.Session, Claim: "task-claim", Task: "task", CWD: approved}
	if err := r.Reserve(t.Context(), task); err != nil {
		t.Fatalf("automatic delegation unavailable: %v", err)
	}
	if _, _, err := r.Attachment(spec.Session); err == nil {
		t.Fatal("reserved binding allowed a new attachment")
	}
	wrongWorkspace := task
	wrongWorkspace.CWD = base
	if _, err := r.Start(t.Context(), wrongWorkspace); err != ErrBinding {
		t.Fatalf("Worker accepted a different working directory: %v", err)
	}
	started, err := r.Start(t.Context(), task)
	if err != nil || !started.Verified || !started.Owned || started.Visible || started.Intervenable ||
		started.Thread != proof.Thread || started.Launch != proof.Launch || started.Turn != "native-turn" {
		t.Fatalf("background start: %+v, %v", started, err)
	}
	if _, _, err := r.WorkerGrant(spec.Session); err != nil {
		t.Fatalf("busy Worker lost its grant: %v", err)
	}

	wrongSession, wrongClaim := task, task
	wrongSession.Session, wrongClaim.Claim = "wrong-session", "wrong-claim"
	for _, attempt := range []struct {
		spec Spec
		turn string
	}{{wrongSession, started.Turn}, {wrongClaim, started.Turn}, {task, "wrong-turn"}} {
		if err := r.Interrupt(t.Context(), attempt.spec, attempt.turn); err != ErrBinding {
			t.Fatalf("mismatched interrupt accepted: %v", err)
		}
	}
	if err := r.Interrupt(t.Context(), task, started.Turn); err != nil {
		t.Fatalf("matching interrupt: %v", err)
	}

	worker.mu.Lock()
	rpc := worker.binding[spec.Session].rpc
	worker.mu.Unlock()
	rpc.Close()
	if _, _, err := r.WorkerGrant(spec.Session); err == nil {
		t.Fatal("closed RPC retained a live grant")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		worker.mu.Lock()
		count := len(worker.binding)
		worker.mu.Unlock()
		if count == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("RPC exit left %d aliases", count)
		}
		time.Sleep(time.Millisecond)
	}
	spec.Space = "space"
	if recovered, err := r.ResumeWorker(t.Context(), spec, proof.Thread); err != nil || !recovered.Verified {
		t.Fatalf("resume approved Worker: %+v, %v", recovered, err)
	}
	if err := r.Reserve(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Start(t.Context(), task); err != nil {
		t.Fatalf("resumed Worker could not start with its approved workspace: %v", err)
	}
}

func TestLegacyTmuxTerminalLaunch(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS uses AppleScript for terminal discovery")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	tmux := filepath.Join(dir, "tmux")
	if err := os.WriteFile(tmux, []byte("#!/bin/sh\nprintf '%s\\n' connie-test\n"), 0755); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	launcher := findTerminal(ctx)
	if launcher.path != tmux {
		t.Fatalf("findTerminal path = %q, want %q", launcher.path, tmux)
	}
	session, err := launcher.launch(ctx, ctx, filepath.Join(dir, "missing"))
	if session != nil {
		session.close()
	}
	if session != nil || !os.IsNotExist(err) {
		t.Fatalf("launch with missing socket directory: session present = %t, err = %v", session != nil, err)
	}
}

func TestCloseDuringWorkerTerminalLaunch(t *testing.T) {
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worker := &Runtime{binding: make(map[string]*binding)}
	r := &Runtime{worker: worker, workspace: workspace}
	launching, resume := make(chan struct{}), make(chan struct{})
	termClosed, cancel := context.WithCancel(t.Context())
	defer cancel()
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	result := make(chan error, 1)
	go func() {
		_, err := r.launchWorker(t.Context(), Spec{Launch: "launch", Session: "session", CWD: workspace}, func() (*terminalSession, error) {
			close(launching)
			<-resume
			return &terminalSession{conn: conn, ctx: termClosed, cancel: cancel}, nil
		})
		result <- err
	}()
	<-launching
	worker.mu.Lock()
	pending := worker.binding["session"]
	worker.mu.Unlock()
	r.Close()
	close(resume)
	if err := <-result; err != ErrUnavailable {
		t.Fatalf("closed Worker launch: %v", err)
	}
	if termClosed.Err() != context.Canceled || len(worker.binding) != 0 || pending.terminal != nil || pending.rpc != nil {
		t.Fatal("closed Worker binding was revived or its terminal was left running")
	}
	if _, err := r.launchWorker(t.Context(), Spec{Launch: "late", CWD: workspace}, func() (*terminalSession, error) {
		t.Error("closed runtime launched a terminal")
		return nil, ErrUnavailable
	}); err == nil {
		t.Fatal("closed runtime accepted a new launch")
	}
}

type replyRecorder struct{ replies []RouterReply }

type workerResultRecorder struct{ proof Evidence }

func (r *workerResultRecorder) Save(proof Evidence) error {
	r.proof = proof
	return nil
}

func (r *workerResultRecorder) Load(claim string) (Evidence, error) {
	return r.proof, nil
}

func TestWorkerResultUsesBoundFinalAnswerWhenReportIsMissing(t *testing.T) {
	for _, test := range []struct{ report, status, want string }{
		{"", "completed", "final answer"},
		{"explicit report", "completed", "explicit report"},
		{"", "failed", ""},
	} {
		recorder := &workerResultRecorder{}
		runtime := &Runtime{store: recorder}
		b := &binding{active: true, summary: test.report, proof: Evidence{
			Spec: Spec{Task: "task"}, Thread: "thread", Turn: "turn",
		}}
		runtime.notification(b, "item/completed", json.RawMessage(`{"threadId":"thread","turnId":"turn","item":{"type":"agentMessage","phase":"final_answer","text":"final answer"}}`))
		runtime.notification(b, "item/completed", json.RawMessage(`{"threadId":"thread","turnId":"turn","item":{"type":"agentMessage","phase":"commentary","text":"commentary"}}`))
		runtime.notification(b, "item/completed", json.RawMessage(`{"threadId":"thread","turnId":"other-turn","item":{"type":"agentMessage","phase":"final_answer","text":"incorrect turn"}}`))
		runtime.notification(b, "turn/completed", json.RawMessage(`{"threadId":"thread","turn":{"id":"turn","status":"`+test.status+`"}}`))
		if recorder.proof.Summary != test.want || recorder.proof.Turn != "turn" {
			t.Fatalf("status %s, report %q: got %+v, expected %q", test.status, test.report, recorder.proof, test.want)
		}
	}
}

func TestLongWorkerFinalAnswerRetainsValidText(t *testing.T) {
	for _, size := range []int{maxWorkerResultBytes, maxWorkerResultBytes + 1} {
		recorder := &workerResultRecorder{}
		runtime := &Runtime{store: recorder}
		b := &binding{active: true, proof: Evidence{Spec: Spec{Task: "task"}, Thread: "thread", Turn: "turn"}}
		prefix := strings.Repeat("x", size%3)
		answer := prefix + strings.Repeat("中", size/3)
		event, err := json.Marshal(map[string]any{
			"threadId": "thread", "turnId": "turn",
			"item": map[string]string{"type": "agentMessage", "phase": "final_answer", "text": answer},
		})
		if err != nil {
			t.Fatal(err)
		}
		runtime.notification(b, "item/completed", event)
		runtime.notification(b, "turn/completed", json.RawMessage(`{"threadId":"thread","turn":{"id":"turn","status":"completed"}}`))
		got := recorder.proof.Summary
		if size == maxWorkerResultBytes {
			if got != answer {
				t.Fatalf("an answer at the byte limit changed: %d bytes", len(got))
			}
			continue
		}
		clipped, marked := strings.CutSuffix(got, workerResultTruncated)
		if !marked || !utf8.ValidString(got) || !strings.HasPrefix(answer, clipped) ||
			len(got) > maxWorkerResultBytes || len(got) < maxWorkerResultBytes-2 {
			t.Fatalf("invalid preview: %d bytes, marked=%t", len(got), marked)
		}
	}
}

func (r *replyRecorder) SaveRouterReply(reply RouterReply) error {
	r.replies = append(r.replies, reply)
	return nil
}

func TestRouterReplyCapture(t *testing.T) {
	for _, tc := range []struct {
		name, status            string
		filter                  string
		retired, unbound, empty bool
		want                    string
		wantOutcome             string
	}{
		{name: "stream only", status: "completed", want: "final answer"},
		{name: "item change", status: "completed", filter: "item", want: "final answer"},
		{name: "shell", status: "completed", filter: "shell", want: "final answer"},
		{name: "dynamic call", status: "completed", filter: "dynamic", want: "final answer"},
		{name: "failure", status: "failed", wantOutcome: "failed"},
		{name: "interrupt", status: "interrupted", wantOutcome: "cancelled"},
		{name: "empty", status: "completed", empty: true, wantOutcome: "no_answer"},
		{name: "commentary only", status: "completed", filter: "commentary", wantOutcome: "no_answer"},
		{name: "finish", status: "completed", retired: true},
		{name: "wake or question", status: "completed", unbound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &replyRecorder{}
			r := &Runtime{tools: func(ctx context.Context, proof Evidence, token, callID, name string, args map[string]string) (any, error) {
				return "ok", nil
			}}
			r.ConfigureRouterReplies(rec)
			b := &binding{active: true, retired: tc.retired, replyMessageID: "message", token: "test", proof: Evidence{Thread: "thread", Turn: "turn"}}
			if tc.unbound {
				b.replyMessageID = ""
			}
			notify := func(method, fields string) {
				t.Helper()
				r.notification(b, method, json.RawMessage(`{"threadId":"thread","turnId":"turn",`+fields+`}`))
			}
			if tc.filter != "" {
				notify("item/agentMessage/delta", `"itemId":"before","delta":"checking first"`)
			}
			switch tc.filter {
			case "commentary":
				notify("item/started", `"item":{"type":"agentMessage","phase":"commentary"}`)
			case "shell":
				notify("item/started", `"item":{"type":"commandExecution"}`)
			case "dynamic":
				if _, err := r.tool(t.Context(), b, toolKeys, "item/tool/call", json.RawMessage(`{"threadId":"thread","turnId":"turn","callId":"call","tool":"space","arguments":{}}`)); err != nil {
					t.Fatal(err)
				}
			}
			item := "before"
			if tc.filter == "item" {
				item = "after"
			}
			notify("item/agentMessage/delta", fmt.Sprintf(`"itemId":%q,"delta":%q`, item, "  "))
			if !tc.empty {
				notify("item/agentMessage/delta", fmt.Sprintf(`"itemId":%q,"delta":"final "`, item))
				notify("item/agentMessage/delta", fmt.Sprintf(`"itemId":%q,"delta":"answer  "`, item))
			}
			terminal := fmt.Sprintf(`"turn":{"id":"turn","status":%q,"items":[{"type":"agentMessage","text":"final answer"}]}`, tc.status)
			notify("turn/completed", terminal)
			notify("turn/completed", terminal)
			if tc.want == "" && tc.wantOutcome == "" {
				if len(rec.replies) != 0 {
					t.Fatal("unexpected writeback")
				}
			} else if len(rec.replies) != 1 || rec.replies[0].MessageID != "message" || rec.replies[0].Text != tc.want || rec.replies[0].Outcome != tc.wantOutcome {
				t.Fatalf("captured replies: %+v", rec.replies)
			}
		})
	}
}

type failingReplyRecorder struct {
	replyRecorder
	failures, saves int
	failDiagnostic  bool
	diagnostics     []string
}

func (r *failingReplyRecorder) SaveRouterReply(reply RouterReply) error {
	r.saves++
	if r.saves <= r.failures {
		return fmt.Errorf("local save failed")
	}
	return r.replyRecorder.SaveRouterReply(reply)
}

func (r *failingReplyRecorder) DiagnoseRouterReplyFailure(messageID string) error {
	if r.failDiagnostic {
		return fmt.Errorf("local diagnostic save failed")
	}
	r.diagnostics = append(r.diagnostics, messageID)
	return nil
}

func TestRouterReplySaveRetry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failures int
	}{
		{name: "recover", failures: 1},
		{name: "exhaust", failures: maxRouterReplySaveAttempts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &failingReplyRecorder{failures: tc.failures, failDiagnostic: true}
			r := &Runtime{}
			r.ConfigureRouterReplies(rec)
			b := &binding{active: true, replyMessageID: "message", proof: Evidence{Thread: "thread", Turn: "turn"}}
			b.appendReplyDelta("item", "private final answer")
			terminal := json.RawMessage(`{"threadId":"thread","turn":{"id":"turn","status":"completed"}}`)
			r.notification(b, "turn/completed", terminal)
			r.notification(b, "turn/completed", terminal)
			if rec.saves != 1 || len(r.pendingRouterReplies) != 1 || b.replyBuf.Len() != 0 {
				t.Fatal("failed save did not transfer the final reply into the pending queue")
			}
			for range maxRouterReplySaveAttempts {
				r.RetryRouterReplies()
			}
			if tc.failures == maxRouterReplySaveAttempts && (len(r.pendingRouterReplies) != 1 || rec.saves != maxRouterReplySaveAttempts) {
				t.Fatal("reply was discarded before the diagnostic succeeded or save attempts exceeded the limit")
			}
			rec.failDiagnostic = false
			r.RetryRouterReplies()
			r.RetryRouterReplies()
			if len(r.pendingRouterReplies) != 0 {
				t.Fatal("handoff remained pending after save or quarantine")
			}
			if tc.failures == 1 {
				if rec.saves != 2 || len(rec.replies) != 1 || rec.replies[0].MessageID != "message" ||
					rec.replies[0].Text != "private final answer" || len(rec.diagnostics) != 0 {
					t.Fatal("final reply was not saved exactly once after recovery")
				}
			} else if rec.saves != maxRouterReplySaveAttempts || len(rec.replies) != 0 ||
				!slices.Equal(rec.diagnostics, []string{"message"}) {
				t.Fatal("exhausted save did not emit exactly one redacted diagnostic")
			}
		})
	}
}

func TestRouterReplyUTF8Limit(t *testing.T) {
	var b binding
	prefix := strings.Repeat("a", maxRouterReplyBytes-1)
	b.appendReplyDelta("first", prefix+"汉")
	b.appendReplyDelta("first", "!")
	if !b.replyCapped || b.replyBuf.String() != prefix || !utf8.ValidString(b.replyBuf.String()) {
		t.Fatal("reply cap split a rune or appended after truncation")
	}
	b.appendReplyDelta("next", "final")
	if b.replyCapped || b.replyBuf.String() != "final" {
		t.Fatal("next item did not reset reply cap")
	}
}

func TestBackgroundWorkerNativeCommandApproval(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, cwd := filepath.Join(base, "worker-home"), filepath.Join(base, "approved")
	for _, path := range []string{home, cwd} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	installSyntheticCodex(t, base)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	r := New(ctx, home, base, "app-server", false)
	defer r.Close()
	r.ConfigureServerOrigin("http://127.0.0.1:8080")
	notices := make(chan string, 1)
	r.ConfigureWorkerApproval(func(ctx context.Context, proof Evidence, id string, notifyRouter bool) error {
		if proof.Task != "task" || proof.Worker != "worker" || proof.Thread != "native-thread" || proof.Turn != "native-turn" {
			t.Errorf("unexpected Worker approval: %+v", proof)
		}
		notices <- id
		return ErrUnavailable // Force immediate Workbench handoff for this test.
	})
	r.EnableWorker(home, base)
	launch := Spec{Space: "space", Session: "session", Launch: "launch", CWD: cwd, ApprovedSpawn: true}
	if _, err := r.Launch(ctx, launch); err != nil {
		t.Fatal(err)
	}
	task := Spec{Space: "space", Session: "session", Claim: "claim", Task: "task", Worker: "worker", CWD: cwd,
		Credential: "test-worker-grant", Text: "synthetic approved command"}
	if err := r.Reserve(ctx, task); err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() {
		receipt, err := r.Start(ctx, task)
		if err == nil && receipt.Turn != "native-turn" {
			err = fmt.Errorf("unexpected turn: %q", receipt.Turn)
		}
		started <- err
	}()
	var id string
	select {
	case id = <-notices:
	case err := <-started:
		t.Fatalf("Worker returned before approval: %v", err)
	case <-ctx.Done():
		t.Fatal("Worker did not request native approval")
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for len(r.RouterApprovalStatus("space").WorkerPending) == 0 {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("Worker request did not reach Workbench")
		}
	}
	if _, err := r.resolveRouterApproval("space", id, "approve"); err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}
}

func TestNativeNotificationSubscriptions(t *testing.T) {
	for _, test := range []struct {
		method, raw             string
		background, tty, router bool
	}{
		{method: "turn/completed", background: true, tty: true, router: true},
		{method: "turn/started"},
		{method: "item/completed", raw: `{"item":{"type":"agentMessage","phase":"final_answer"}}`, background: true, tty: true, router: true},
		{method: "item/completed", raw: `{"item":{"type":"agentMessage","phase":"commentary"}}`},
		{method: "item/completed", raw: `{"item":{"type":"commandExecution"}}`},
		{method: "item/started", router: true},
		{method: "item/agentMessage/delta", tty: true, router: true},
		{method: "item/commandExecution/outputDelta"},
		{method: "thread/tokenUsage/updated"},
	} {
		raw := json.RawMessage(test.raw)
		if got := acceptNativeNotification(false, false, test.method, raw); got != test.background {
			t.Errorf("background Worker %s %s: accepted %t, want %t", test.method, raw, got, test.background)
		}
		if got := acceptNativeNotification(false, true, test.method, raw); got != test.tty {
			t.Errorf("terminal Worker %s %s: accepted %t, want %t", test.method, raw, got, test.tty)
		}
		if got := acceptNativeNotification(true, false, test.method, raw); got != test.router {
			t.Errorf("Router %s %s: accepted %t, want %t", test.method, raw, got, test.router)
		}
	}
}

func TestWorkerNativeAskUsesExistingToolHandler(t *testing.T) {
	r := &Runtime{}
	r.Configure(func(ctx context.Context, proof Evidence, token, callID, name string, args map[string]string) (any, error) {
		if proof.Worker != "worker" || proof.Turn != "turn" || token != "worker-grant" ||
			callID != "ask-call" || name != "ask" || args["text"] != "Any update?" {
			t.Fatal("native ask lost its verified Worker context")
		}
		return map[string]string{"kind": "message", "work_id": "sent"}, nil
	}, nil)
	b := &binding{active: true, token: "worker-grant", proof: Evidence{Spec: Spec{Worker: "worker"}, Thread: "thread", Turn: "turn"}}
	call := json.RawMessage(`{"threadId":"thread","turnId":"turn","callId":"ask-call","tool":"ask","arguments":{"text":"Any update?"}}`)
	result, err := r.tool(t.Context(), b, workerToolKeys, "item/tool/call", call)
	var response struct {
		ContentItems []struct{ Text string }
		Success      bool
	}
	raw, marshalErr := json.Marshal(result)
	if err != nil || marshalErr != nil || json.Unmarshal(raw, &response) != nil || !response.Success ||
		len(response.ContentItems) != 1 || !strings.Contains(response.ContentItems[0].Text, `"work_id":"sent"`) {
		t.Fatalf("native ask response: %s, %v, %v", raw, err, marshalErr)
	}
}

func TestWorkerReadsCollabWithoutShell(t *testing.T) {
	r := &Runtime{}
	b := &binding{active: true, proof: Evidence{Thread: "thread", Turn: "turn"}}
	call := json.RawMessage(`{"threadId":"thread","turnId":"turn","callId":"guide","tool":"collab","arguments":{}}`)
	got, err := r.tool(t.Context(), b, workerToolKeys, "item/tool/call", call)
	guide := skills.WorkerGuide()
	if err != nil || !reflect.DeepEqual(got, toolResult(guide)) || len(guide) > MaxToolResultBytes ||
		!strings.Contains(guide, "next_offset") || !strings.Contains(guide, "report(summary)") ||
		strings.Contains(guide, "connie approvals approve") {
		t.Fatalf("invalid controlled guide: %v", err)
	}
	b.approvalReview = "review"
	if _, err = r.tool(t.Context(), b, workerToolKeys, "item/tool/call", call); err != ErrBinding {
		t.Fatalf("tool accepted in dedicated review: %v", err)
	}
}
