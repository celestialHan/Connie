package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestLifecycleWithoutNode(t *testing.T) {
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
	build := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-trimpath", "-o", binary, "./server/cmd/connie")
	build.Dir = "../.."
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOPROXY=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	home := filepath.Join(dir, "home")
	run := func(args ...string) map[string]any {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, append(args, "--json")...)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "CONNIE_HOME=" + home, "PATH=" + dir}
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
		cmd := exec.Command(binary, "stop")
		cmd.Env = []string{"CONNIE_HOME=" + home, "PATH=" + dir}
		_ = cmd.Run()
	}()
	start := run("up", "--mock", "--port", port, "--no-open")
	if start["runtime"] != "go" || start["host_mode"] != "mock" || start["state"] != "running" {
		t.Fatal(start)
	}
	second := run("up", "--mock", "--port", port, "--no-open")
	if second["server_pid"] != start["server_pid"] || second["daemon_pid"] != start["daemon_pid"] {
		t.Fatal(second)
	}
	if got := run("login"); got["state"] != "authenticated" {
		t.Fatal(got)
	}
	workspace := filepath.Join(home, "data", "workspace")
	created := run("collab", "start", "--session", "cs_test-session", "--cwd", workspace, "--goal", "integration test")
	if created["state"] != "attached" || created["attach_mode"] != "cooperative" {
		t.Fatal(created)
	}
	if inbox := run("inbox", "--session", "cs_test-session"); inbox["cursor"] == nil || inbox["items"] == nil {
		t.Fatal(inbox)
	}
	run("stop", "--component", "server")
	after := run("up", "--mock", "--port", port, "--no-open")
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
