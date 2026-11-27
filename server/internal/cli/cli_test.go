package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTransitionExplicitSelection(t *testing.T) {
	for _, test := range []struct {
		name   string
		args   []string
		want   []string
		root   string
		reason string
	}{
		{"explicit", []string{"--json", "--daemon-runtime=node", "--legacy-root", "/package", "--mock"}, []string{"--json", "--mock"}, "/package", ""},
		{"missing", nil, nil, "", "transition_runtime_required"},
		{"duplicate", []string{"--daemon-runtime=node", "--daemon-runtime=node"}, nil, "", "invalid_options"},
		{"empty", []string{"--legacy-root="}, nil, "", "invalid_options"},
		{"delimiter", []string{"--", "--daemon-runtime=node", "--legacy-root=/package"}, nil, "", "transition_runtime_required"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, root, reason := transitionArgs(test.args)
			if test.reason == "" && !reflect.DeepEqual(got, test.want) || root != test.root || reason != test.reason {
				t.Fatalf("arguments = %v, root = %q, reason = %q", got, root, reason)
			}
		})
	}
}

func TestTransitionEntryTrust(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(root, "local")
	if err := os.Mkdir(local, 0700); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(local, "stage-a-transition.mjs")
	if err := os.WriteFile(entry, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := transitionEntry(root); err != nil || got != entry {
		t.Fatalf("transition entry = %q, %v", got, err)
	}
	link := filepath.Join(t.TempDir(), "package")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if _, err := transitionEntry(link); err == nil {
		t.Fatal("allowed a symlinked package")
	}
	if err := os.Chmod(local, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := transitionEntry(root); err == nil {
		t.Fatal("allowed a writable package directory")
	}
}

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

func TestTransitionProviderEnvironment(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(root, "local")
	if err := os.Mkdir(local, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "stage-a-transition.mjs"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Stand in for Node and inspect the environment actually passed to exec.
	node := "#!/bin/sh\nprintf '%s|%s|%s' \"${CONNIE_SESSION_PROVIDER-unset}\" \"${NODE_OPTIONS-unset}\" \"${NODE_PATH-unset}\"\n"
	if err := os.WriteFile(filepath.Join(root, "node"), []byte(node), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"attach", "--space", "test"}, "unset"},
		{[]string{"status"}, "unset"},
		{[]string{"daemon", "--json", "status"}, "unset"},
		{[]string{"daemon", "stop"}, "unset"},
		{[]string{"daemon", "start"}, "/test/provider.mjs"},
		{[]string{"daemon", "--server", "http://127.0.0.1"}, "/test/provider.mjs"},
		{[]string{"up"}, "/test/provider.mjs"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			cmd := cliProcess(t, append(tc.args, "--daemon-runtime=node", "--legacy-root", root)...)
			cmd.Env = append(cmd.Env, "PATH="+root, "CONNIE_SESSION_PROVIDER=/test/provider.mjs", "NODE_OPTIONS=test", "NODE_PATH=test")
			got, err := cmd.CombinedOutput()
			if err != nil || string(got) != tc.want+"|unset|unset" {
				t.Fatalf("transition environment = %q (%v)", got, err)
			}
		})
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
