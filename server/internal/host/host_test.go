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
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSyntheticCodexProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" || os.Args[3] != "app-server" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	home := os.Getenv("CODEX_HOME")
	if home == "" || os.Getenv("HOME") != home || os.Getenv("CONNIE_USER_TOKEN") != "" || os.Getenv("CONNIE_HOME") != "" {
		os.Exit(9)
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
			result = map[string]any{"config": map[string]any{"approval_policy": "never", "sandbox_mode": "read-only",
				"web_search": "disabled", "features": map[string]bool{"shell_tool": slices.Contains(os.Args, "features.shell_tool=true"), "unified_exec": false, "hooks": false, "apps": false}}}
		case "thread/start":
			shell := slices.Contains(os.Args, "features.shell_tool=true")
			instruction := "You are a Connie Worker. Work within the task scope and call report with a short summary before ending a delegated turn."
			wantTools := []string{"ask", "context", "report", "workspace_list"}
			origin, space, token := os.Getenv("CONNIE_SERVER"), os.Getenv("CONNIE_SPACE_ID"), os.Getenv("CONNIE_ROUTER_TOKEN")
			if shell {
				instruction = "You are the Connie Router. Use Connie coordination tools to read the space and coordinate work.\n\n" + routerSkillInstruction
				wantTools = []string{"cancel", "dispatch", "finish", "log", "space", "spawn", "steer", "workers"}
				exe, err := os.Executable()
				first, _, _ := strings.Cut(os.Getenv("PATH"), string(os.PathListSeparator))
				if err != nil || first != filepath.Dir(exe) || slices.Contains(os.Args, "features.skills=false") {
					os.Exit(10)
				}
				if frame.Params["ephemeral"] != true && filepath.Base(home) == "profile" && (origin != "http://127.0.0.1:8080" || space != "space" || token != "test-router-grant") {
					os.Exit(11)
				}
			} else if origin != "" || space != "" || token != "" || !slices.Contains(os.Args, "features.skills=false") || !slices.Contains(os.Args, "features.shell_tool=false") {
				os.Exit(12)
			}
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
			if filepath.Base(cwd) == "mismatched-thread" {
				cwd = filepath.Dir(cwd)
			}
			result = map[string]any{"thread": map[string]string{"id": "native-thread"}, "cwd": cwd,
				"approvalPolicy": "never", "sandbox": map[string]any{"type": "readOnly", "networkAccess": false}}
		case "turn/start":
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
	spec := Spec{Claim: "claim", Session: "session", Space: "space", Credential: "test-router-grant"}
	proof, err := runtime.StartRouter(ctx, spec)
	if err != nil || !proof.Owned || !proof.Verified || proof.Source != "codex_rpc" || proof.Thread != "native-thread" {
		t.Fatalf("start: %+v, %v", proof, err)
	}
	spec.Work, spec.ReplyMessageID = "message", "message"
	receipt, err := runtime.Input(ctx, spec, "synthetic input")
	if err != nil || receipt.Turn != "native-turn" || receipt.Work != "message" {
		t.Fatalf("input: %+v, %v", receipt, err)
	}
	spec.ReplyMessageID = "other-message"
	if _, err = runtime.Input(ctx, spec, "while busy"); err != ErrBusy {
		t.Fatalf("concurrent turn received: %v", err)
	}
	runtime.Close()
	if _, err = runtime.Reconcile(ctx, spec); err == nil {
		t.Fatal("closed RPC yielded trusted stopping evidence")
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

	spec := Spec{Launch: "launch", Session: "session", Claim: "claim", CWD: mismatched}
	if _, err := r.Launch(t.Context(), spec); err != ErrBinding {
		t.Fatalf("mismatched native directory accepted: %v", err)
	}
	spec.CWD = approved
	proof, err := r.Launch(t.Context(), spec)
	if err != nil || !proof.Verified || !proof.Owned || proof.CWD != approved || proof.Visible || proof.Intervenable {
		t.Fatalf("Worker launch: %+v, %v", proof, err)
	}
	if _, secret, err := r.Attachment(spec.Session); err != nil || secret == "" {
		t.Fatalf("background attachment unavailable: %v", err)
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
	}{
		{name: "stream only", status: "completed", want: "final answer"},
		{name: "item change", status: "completed", filter: "item", want: "final answer"},
		{name: "shell", status: "completed", filter: "shell", want: "final answer"},
		{name: "dynamic call", status: "completed", filter: "dynamic", want: "final answer"},
		{name: "failure", status: "failed"},
		{name: "interrupt", status: "interrupted"},
		{name: "empty", status: "completed", empty: true},
		{name: "commentary only", status: "completed", filter: "commentary"},
		{name: "finish", status: "completed", retired: true},
		{name: "wake or question", status: "completed", unbound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &replyRecorder{}
			r := &Runtime{tools: func(_ context.Context, _ Evidence, _, _, _ string, _ map[string]string) (any, error) {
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
			if tc.want == "" {
				if len(rec.replies) != 0 {
					t.Fatal("unexpected writeback")
				}
			} else if len(rec.replies) != 1 || rec.replies[0].MessageID != "message" || rec.replies[0].Text != tc.want {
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
