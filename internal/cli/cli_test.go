package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"
	"testing"
	"time"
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
		if _, err := collaboration(t.Context(), home, "collab log", tc.args); err != nil {
			t.Fatal(err)
		}
		if got, want := <-requested, "/v1/collab/spaces/test-space/log"+tc.query; got != want {
			t.Fatalf("request was %q, expected %q", got, want)
		}
	}
	for _, args := range [][]string{{"--after", "-1"}, {"--limit", "0"}, {"--limit", "101"}} {
		if _, err := collaboration(t.Context(), home, "collab log", args); !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("invalid options accepted: %v, %v", args, err)
		}
	}
}
