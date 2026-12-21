package managed

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"connie/internal/daemon/model"
	"connie/internal/daemon/prompt"
	"connie/internal/daemon/runtime"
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
	workerSocket, workerKey := os.Getenv("CONNIE_WORKER_SOCKET"), os.Getenv("CONNIE_WORKER_SESSION")
	if (workerKey != "" || workerSocket != "") && (!filepath.IsAbs(workerSocket) || len(workerKey) != 32 || routerKey != "" || routerSocket != "") {
		os.Exit(25)
	}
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
	routerInstruction := prompt.RouterGuidance(os.Getenv("CONNIE_SPACE_ID"), os.Getenv("CONNIE_SERVER") == "http://127.0.0.1:8080")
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
			instruction := prompt.ControlledGuidance("space", approval == "on-request")
			origin, space := os.Getenv("CONNIE_SERVER"), os.Getenv("CONNIE_SPACE_ID")
			if router {
				if workerKey != "" {
					os.Exit(26)
				}
				instruction = routerInstruction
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
			} else if strings.Contains(instruction, "require_escalated") != (approval == "on-request") {
				os.Exit(24)
			}
			tools, ok := frame.Params["dynamicTools"].([]any)
			if !ok || len(tools) != 0 || frame.Params["ephemeral"] != true && frame.Params["developerInstructions"] != instruction {
				os.Exit(13)
			}
			cwd, err := os.Getwd()
			if err != nil || frame.Params["cwd"] != cwd {
				os.Exit(5)
			}
			if !router && frame.Params["ephemeral"] != true && !shell {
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
				router && (!hasRouterAccess || frame.Params["developerInstructions"] != routerInstruction) ||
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
	h := newHost(ctx, Config{RouterHome: picker, RouterWork: work, WorkerHome: workerHome, Workspace: work})
	defer h.Close()
	spec := model.Spec{Launch: "launch", Session: "session", Space: "space", CWD: work, ApprovedSpawn: true}
	if _, err := h.ResumeWorker(ctx, spec, ""); err != ErrBinding {
		t.Fatalf("worker recovery accepted missing thread ID: %v", err)
	}
	proof, err := h.ResumeWorker(ctx, spec, "native-thread")
	if err != nil || proof.Session != spec.Session || proof.Space != spec.Space || proof.Thread != "native-thread" ||
		!proof.Owned || !proof.Verified || proof.Visible || proof.Turn != "" {
		t.Fatalf("resume background Worker: %+v, %v", proof, err)
	}
	if err := h.Reserve(ctx, model.Spec{Session: spec.Session, Task: "queued-task"}); err != nil {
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
	cfg := Config{RouterHome: isolated, RouterWork: cwd, ServerOrigin: "http://127.0.0.1:8080", AgentSocket: filepath.Join(base, "router.sock")}
	h := newHost(ctx, cfg)
	defer h.Close()
	if c := h.Probe(); !c.Resume || c.Version != "0.171.0-alpha.13.2" || c.Backend != "app-server" {
		t.Fatalf("probe: %+v", c)
	}
	spec := model.Spec{Claim: "claim", Session: "session", Space: "space", Credential: "test-router-grant"}
	proof, err := h.StartRouter(ctx, spec)
	if err != nil || !proof.Owned || !proof.Verified || proof.Source != "codex_rpc" || proof.Thread != "native-thread" ||
		proof.CWD != filepath.Join(cwd, spec.Session) {
		t.Fatalf("start: %+v, %v", proof, err)
	}
	if err := os.Symlink(base, filepath.Join(cwd, "symlink")); err != nil {
		t.Fatal(err)
	}
	if _, err := h.StartRouter(ctx, model.Spec{Claim: "unsafe", Session: "symlink"}); err == nil {
		t.Fatal("Router accepted a symlink working directory")
	}
	mismatch := model.Spec{Claim: "no-network", Session: "mismatched-network", Space: spec.Space, Credential: spec.Credential}
	if _, err := h.StartRouter(ctx, mismatch); err != ErrBinding {
		t.Fatalf("Router accepted a different network policy: %v", err)
	}
	spec.Work, spec.ReplyMessageID = "message", "message"
	approvalHome := filepath.Join(base, "approval-profile")
	if err := os.Mkdir(approvalHome, 0700); err != nil {
		t.Fatal(err)
	}
	approvalHost := newHost(ctx, Config{RouterHome: approvalHome, RouterWork: cwd, ServerOrigin: cfg.ServerOrigin})
	defer approvalHost.Close()
	approvalSpec := spec
	approvalSpec.Claim, approvalSpec.Session, approvalSpec.Space = "approval-claim", "approval-session", "approval-space"
	if _, err := approvalHost.StartRouter(ctx, approvalSpec); err != nil {
		t.Fatalf("start approval Router: %v", err)
	}
	type turnStart struct {
		receipt Evidence
		err     error
	}
	started := make(chan turnStart, 1)
	go func(input model.Spec) {
		receipt, err := approvalHost.Input(ctx, input, "synthetic approved command")
		started <- turnStart{receipt, err}
	}(approvalSpec)
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	pending := approvalHost.RouterApprovalStatus(approvalSpec.Space).Pending
	for pending == nil {
		select {
		case <-poll.C:
			pending = approvalHost.RouterApprovalStatus(approvalSpec.Space).Pending
		case got := <-started:
			t.Fatalf("turn returned before the command was approved: %+v, %v", got.receipt, got.err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for native command approval")
		}
	}
	if pending.Command != "touch /approved/demo" || pending.CWD != "/approved" {
		t.Fatalf("unexpected native command: %q in %q", pending.Command, pending.CWD)
	}
	if state, err := approvalHost.resolveRouterApproval(approvalSpec.Space, pending.ID, "approve"); err != nil || state != "approved" {
		t.Fatalf("approval returned %q, %v", state, err)
	}
	got := <-started
	if got.err != nil || got.receipt.Turn != "native-turn" || got.receipt.Work != "message" {
		t.Fatalf("input: %+v, %v", got.receipt, got.err)
	}

	receipt, err := h.Input(ctx, spec, "synthetic input", Image{MediaType: "image/png", Bytes: []byte("synthetic PNG bytes")})
	if err != nil || receipt.Turn != "native-turn" || receipt.Work != "message" {
		t.Fatalf("input: %+v, %v", receipt, err)
	}
	h.mu.Lock()
	key := h.binding[spec.Claim].shellKey
	h.mu.Unlock()
	if bound, ok := h.RouterShellBinding(key); !ok || bound.Space != spec.Space || bound.Turn != receipt.Turn {
		t.Fatal("Router CLI not scoped to the active turn")
	}
	spec.ReplyMessageID = "other-message"
	if _, err = h.Input(ctx, spec, "while busy"); err != ErrBusy {
		t.Fatalf("concurrent turn received: %v", err)
	}
	h.Close()
	if _, ok := h.RouterShellBinding(key); ok {
		t.Fatal("closed Router kept CLI access")
	}
	if files, err := filepath.Glob(filepath.Join(isolated, "turn-images-*")); err != nil || len(files) != 0 {
		t.Fatalf("turn image files remain after close: %v, %v", files, err)
	}
	if _, err = h.Reconcile(ctx, spec); err == nil {
		t.Fatal("closed RPC yielded trusted stopping evidence")
	}
	reopened := newHost(ctx, cfg)
	defer reopened.Close()
	spec.Claim = "restored"
	recovered, err := reopened.ResumeRouter(ctx, spec, "")
	if err != nil || !recovered.Owned || !recovered.Verified || recovered.Thread != proof.Thread || recovered.Session != proof.Session {
		t.Fatalf("recover legacy Router: %+v, %v", recovered, err)
	}
	if replay, err := reopened.Reconcile(ctx, spec); err != nil || replay.Turn != "" {
		t.Fatalf("recovery started an unexpected turn: %+v, %v", replay, err)
	}
	reopened.mu.Lock()
	resumedKey := reopened.binding[spec.Claim].shellKey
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
	real := newHost(t.Context(), Config{RouterHome: isolated, RouterWork: base})
	if cap := real.Probe(); cap.Resume || cap.State != "degraded" || cap.Backend == "mock" {
		t.Fatal(cap)
	}
	mock := newHost(t.Context(), Config{RouterHome: isolated, RouterWork: base, Mock: true})
	defer mock.Close()
	if proof, err := mock.StartRouter(t.Context(), model.Spec{Claim: "claim", Session: "session"}); err != nil || proof.Source != "explicit_mock" {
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
	r := newHost(t.Context(), Config{
		RouterHome: profile, RouterWork: routerWork, WorkerHome: profile, Workspace: base,
		AgentSocket: filepath.Join(base, "worker.sock"),
	})
	defer r.Close()
	worker := r.worker
	if caps := r.Probe(); caps.State != "ready" || !caps.BackgroundSpawn || !caps.BindExisting || !caps.InputBusy || caps.Visible || !caps.Exclusive || !caps.Steer {
		t.Fatalf("background host unavailable: %+v", caps)
	}

	spec := model.Spec{Launch: "launch", Session: "session", Claim: "claim", Space: "space", CWD: mismatched, ApprovedSpawn: true}
	if _, err := r.Launch(t.Context(), spec); err != ErrBinding {
		t.Fatalf("mismatched native directory accepted: %v", err)
	}
	unapproved := model.Spec{Launch: "local", Session: "local", Space: "space", CWD: base}
	if _, err := r.Launch(t.Context(), unapproved); err != ErrBinding {
		t.Fatalf("unapproved launch: %v", err)
	}
	if _, err := r.ResumeWorker(t.Context(), unapproved, "native-thread"); err != ErrBinding {
		t.Fatalf("unapproved resume: %v", err)
	}
	spec.CWD = approved
	proof, err := r.Launch(t.Context(), spec)
	if err != nil || !proof.Verified || !proof.Owned || proof.CWD != approved || proof.Visible {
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
	worker.mu.Lock()
	key := worker.binding[spec.Session].shellKey
	worker.mu.Unlock()
	if _, _, ok := r.WorkerShellBinding(key); key == "" || ok {
		t.Fatal("idle Worker received CLI access")
	}
	task := model.Spec{Session: spec.Session, Claim: "task-claim", Task: "task", Space: spec.Space, CWD: approved, Worker: "member", Credential: "turn-token", InboxItem: "note"}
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
	if err != nil || !started.Verified || !started.Owned || started.Visible ||
		started.Thread != proof.Thread || started.Launch != proof.Launch || started.Turn != "native-turn" {
		t.Fatalf("background start: %+v, %v", started, err)
	}
	if _, _, err := r.WorkerGrant(spec.Session); err != nil {
		t.Fatalf("busy Worker lost its grant: %v", err)
	}

	turn, token, ok := r.WorkerShellBinding(key)
	if !ok || token != task.Credential || turn.Task != task.Task || turn.InboxItem != task.InboxItem {
		t.Fatal("Worker CLI lost its task binding")
	}
	if _, ok := r.RouterShellBinding(key); ok {
		t.Fatal("Worker key authorized Router CLI")
	}
	stale := turn
	stale.Turn = "previous"
	if r.QueueWorkerReport(key, stale, "wrong") == nil || r.QueueWorkerReport(key, turn, "done") != nil || r.QueueWorkerReport(key, turn, "again") == nil {
		t.Fatal("expected exactly one report from the verified turn")
	}
	wrongSession, wrongClaim := task, task
	wrongSession.Session, wrongClaim.Claim = "wrong-session", "wrong-claim"
	for _, attempt := range []struct {
		spec model.Spec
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
	connection := worker.binding[spec.Session].connection
	worker.mu.Unlock()
	runtime.Local().CloseSession(connection)
	if _, _, ok := r.WorkerShellBinding(key); ok {
		t.Fatal("closed worker retained CLI access")
	}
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

type replyRecorder struct{ replies []AgentReply }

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
		{"", "succeeded", "final answer"},
		{"explicit report", "succeeded", "explicit report"},
		{"", "failed", ""},
	} {
		recorder := &workerResultRecorder{}
		h := &host{store: recorder}
		b := &binding{active: true, summary: test.report, proof: Evidence{
			Spec: model.Spec{Task: "task"}, Thread: "thread", Turn: "turn",
		}}
		h.notification(b, runtime.Event{Kind: runtime.FinalAnswer, ThreadID: "thread", TurnID: "turn", Text: "final answer"})
		h.notification(b, runtime.Event{Kind: runtime.FinalAnswer, ThreadID: "thread", TurnID: "other-turn", Text: "incorrect turn"})
		h.notification(b, runtime.Event{Kind: runtime.TurnCompleted, ThreadID: "thread", TurnID: "turn", State: test.status})
		if recorder.proof.Summary != test.want || recorder.proof.Turn != "turn" {
			t.Fatalf("status %s, report %q: got %+v, expected %q", test.status, test.report, recorder.proof, test.want)
		}
	}
}

func TestLongWorkerFinalAnswerRetainsValidText(t *testing.T) {
	for _, size := range []int{maxWorkerResultBytes, maxWorkerResultBytes + 1} {
		recorder := &workerResultRecorder{}
		h := &host{store: recorder}
		b := &binding{active: true, proof: Evidence{Spec: model.Spec{Task: "task"}, Thread: "thread", Turn: "turn"}}
		prefix := strings.Repeat("x", size%3)
		answer := prefix + strings.Repeat("中", size/3)
		h.notification(b, runtime.Event{Kind: runtime.FinalAnswer, ThreadID: "thread", TurnID: "turn", Text: answer})
		h.notification(b, runtime.Event{Kind: runtime.TurnCompleted, ThreadID: "thread", TurnID: "turn", State: "succeeded"})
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

func (r *replyRecorder) CanAcceptReply(active int) bool { return true }

func (r *replyRecorder) RecordReply(reply AgentReply) {
	r.replies = append(r.replies, reply)
}

func TestRouterReplyCapture(t *testing.T) {
	for _, tc := range []struct {
		name, status            string
		filter                  string
		retired, unbound, empty bool
		want                    string
		wantOutcome             string
	}{
		{name: "stream only", status: "succeeded", want: "final answer"},
		{name: "item change", status: "succeeded", filter: "item", want: "final answer"},
		{name: "shell", status: "succeeded", filter: "shell", want: "final answer"},
		{name: "failure", status: "failed", wantOutcome: "failed"},
		{name: "interrupt", status: "cancelled", wantOutcome: "cancelled"},
		{name: "empty", status: "succeeded", empty: true, wantOutcome: "no_answer"},
		{name: "commentary only", status: "succeeded", filter: "commentary", wantOutcome: "no_answer"},
		{name: "finish", status: "succeeded", retired: true},
		{name: "wake or question", status: "succeeded", unbound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &replyRecorder{}
			r := newHost(t.Context(), Config{Mock: true})
			defer r.Close()
			r.GetHooks().ConfigureReplies(rec)
			b := &binding{active: true, retired: tc.retired, replyMessageID: "message", token: "test", proof: Evidence{Thread: "thread", Turn: "turn"}}
			if tc.unbound {
				b.replyMessageID = ""
			}
			notify := func(event runtime.Event) {
				event.ThreadID, event.TurnID = "thread", "turn"
				r.notification(b, event)
			}
			if tc.filter != "" {
				notify(runtime.Event{Kind: runtime.TextDelta, ItemID: "before", Text: "checking first"})
			}
			if tc.filter == "commentary" || tc.filter == "shell" {
				notify(runtime.Event{Kind: runtime.ItemStarted, Commentary: tc.filter == "commentary", ResetText: true})
			}
			item := "before"
			if tc.filter == "item" {
				item = "after"
			}
			notify(runtime.Event{Kind: runtime.TextDelta, ItemID: item, Text: "  "})
			if !tc.empty {
				notify(runtime.Event{Kind: runtime.TextDelta, ItemID: item, Text: "final "})
				notify(runtime.Event{Kind: runtime.TextDelta, ItemID: item, Text: "answer  "})
			}
			terminal := runtime.Event{Kind: runtime.TurnCompleted, State: tc.status}
			notify(terminal)
			notify(terminal)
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

func TestRouterReplyUTF8Limit(t *testing.T) {
	var b binding
	prefix := strings.Repeat("a", maxReplyBytes-1)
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
	r := newHost(ctx, Config{
		RouterHome: home, RouterWork: base, WorkerHome: home, Workspace: base,
		ServerOrigin: "http://127.0.0.1:8080",
	})
	defer r.Close()
	notices := make(chan string, 1)
	r.ConfigureWorkerApproval(func(ctx context.Context, proof Evidence, id string, notifyRouter bool) error {
		if proof.Task != "task" || proof.Worker != "worker" || proof.Thread != "native-thread" || proof.Turn != "native-turn" {
			t.Errorf("unexpected Worker approval: %+v", proof)
		}
		notices <- id
		return ErrUnavailable // Force immediate Workbench handoff for this test.
	})
	launch := model.Spec{Space: "space", Session: "session", Launch: "launch", CWD: cwd, ApprovedSpawn: true}
	if _, err := r.Launch(ctx, launch); err != nil {
		t.Fatal(err)
	}
	task := model.Spec{Space: "space", Session: "session", Claim: "claim", Task: "task", Worker: "worker", CWD: cwd,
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

func TestWorkerReplyCapture(t *testing.T) {
	rec := &replyRecorder{}
	r := newHost(t.Context(), Config{Mock: true})
	r.worker = newRoleHost(t.Context(), "", "", "worker", true)
	defer r.Close()
	r.GetHooks().ConfigureReplies(rec)
	spec := model.Spec{Session: "session", Space: "space", Worker: "worker", MemberEpoch: 5}
	b := &binding{active: true, replyMessageID: "private", proof: Evidence{Spec: spec, Thread: "thread", Turn: "turn"}}
	notify := func(e runtime.Event) {
		e.ThreadID, e.TurnID = "thread", "turn"
		r.worker.notification(b, e)
	}
	notify(runtime.Event{Kind: runtime.TextDelta, Text: "draft"})
	notify(runtime.Event{Kind: runtime.FinalAnswer, Text: "final"})
	notify(runtime.Event{Kind: runtime.TurnCompleted, State: "succeeded"})
	notify(runtime.Event{Kind: runtime.TurnCompleted, State: "succeeded"})
	want := AgentReply{Worker: "worker", MemberEpoch: 5, Space: "space", Session: "session", MessageID: "private", Thread: "thread", Turn: "turn", Text: "final"}
	if len(rec.replies) != 1 || rec.replies[0] != want {
		t.Fatalf("worker reply: %+v", rec.replies)
	}
}
