package host

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSyntheticCodexProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" || os.Args[3] != "app-server" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	home := os.Getenv("CODEX_HOME")
	if home == "" || os.Getenv("HOME") != home || os.Getenv("CONNIE_USER_TOKEN") != "" {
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
				"web_search": "disabled", "features": map[string]bool{"shell_tool": false, "unified_exec": false, "hooks": false, "apps": false}}}
		case "thread/start":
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
	spec := Spec{Claim: "claim", Session: "session", Space: "space"}
	proof, err := runtime.StartRouter(ctx, spec)
	if err != nil || !proof.Owned || !proof.Verified || proof.Source != "codex_rpc" || proof.Thread != "native-thread" {
		t.Fatalf("start: %+v, %v", proof, err)
	}
	spec.Work = "message"
	receipt, err := runtime.Input(ctx, spec, "synthetic input")
	if err != nil || receipt.Turn != "native-turn" || receipt.Work != "message" {
		t.Fatalf("input: %+v, %v", receipt, err)
	}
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
	worker := New(t.Context(), profile, routerWork, "app-server", false)
	r := &Runtime{worker: worker, workspace: base, caps: Capabilities{Visible: true}}
	defer r.Close()
	if !worker.Probe().Resume {
		t.Fatalf("fixture host unavailable: %+v", worker.Probe())
	}
	rejectTerminal := func() (*terminalSession, error) { return nil, ErrUnavailable }
	for range 49 {
		if _, err := r.launchWorker(t.Context(), Spec{Launch: ID(), CWD: approved}, rejectTerminal); err != ErrUnavailable {
			t.Fatalf("failed terminal leaked a binding: %v", err)
		}
	}

	var peer net.Conn
	makeTerminal := func() (*terminalSession, error) {
		conn, other := net.Pipe()
		peer = other
		ctx, cancel := context.WithCancel(t.Context())
		return &terminalSession{conn: conn, output: make(chan string, 32), ctx: ctx, cancel: cancel}, nil
	}
	spec := Spec{Launch: "launch", Session: "session", Claim: "claim", CWD: mismatched}
	if _, err := r.launchWorker(t.Context(), spec, makeTerminal); err != ErrBinding {
		t.Fatalf("mismatched native directory accepted: %v", err)
	}
	peer.Close()
	spec.CWD = approved
	proof, err := r.launchWorker(t.Context(), spec, makeTerminal)
	if err != nil || !proof.Verified || proof.CWD != approved {
		t.Fatalf("Worker launch: %+v, %v", proof, err)
	}
	defer peer.Close()

	worker.mu.Lock()
	rpc := worker.binding[spec.Session].rpc
	worker.mu.Unlock()
	rpc.Close()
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

func TestCloseDuringWorkerTerminalLaunch(t *testing.T) {
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worker := &Runtime{binding: make(map[string]*binding)}
	r := &Runtime{worker: worker, workspace: workspace, caps: Capabilities{Visible: true}}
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
