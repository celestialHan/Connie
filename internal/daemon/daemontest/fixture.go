// Package daemontest provides shared fixtures for Daemon tests.
package daemontest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/serverapi"
)

type TransportFunc func(r *http.Request) (*http.Response, error)

func (f TransportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func Store(t *testing.T) *store.Store {
	t.Helper()
	path := t.TempDir()
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(path, "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func HTTP(handler http.Handler) *serverapi.HTTP {
	return serverapi.NewWithClient("http://connie.invalid", &http.Client{Transport: TransportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/collab/workbench/") {
			r.Host = "127.0.0.1"
			r.Header.Set("Origin", "http://"+r.Host)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		return rec.Result(), nil
	})})
}

func sessionHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("TRAECLI_HOME", filepath.Join(home, ".trae"))
	return home
}

func DiscoverableClaudeSession(t *testing.T) (string, runtime.Candidate) {
	t.Helper()
	home := sessionHome(t)
	return home, writeSession(t, home, home, "claude_code", "Prepare the release plan")
}

func writeSession(t *testing.T, home, cwd, agentType, title string) runtime.Candidate {
	t.Helper()
	const native = "01900000-0000-4000-a000-000012345678"
	rollout := "rollout-2026-12-01T12-00-00-" + native + ".jsonl"
	path := filepath.Join(home, ".codex", "sessions", "2026", "12", "01", rollout)
	env := map[string]string{"CODEX_THREAD_ID": native}
	rows := []map[string]any{
		{"type": "session_meta", "payload": map[string]string{"id": native, "cwd": cwd}},
		{"type": "event_msg", "payload": map[string]string{"type": "user_message", "message": title}},
	}
	switch agentType {
	case "claude_code":
		path = filepath.Join(home, ".claude", "projects", "stored-project", native+".jsonl")
		env = map[string]string{"CLAUDE_CODE_SESSION_ID": native}
		rows = []map[string]any{{"type": "user", "sessionId": native, "cwd": cwd, "message": map[string]string{"content": title}}}
	case "trae":
		path = filepath.Join(home, ".trae", "cli", "sessions", "2026", "12", "01", rollout)
		env = map[string]string{"TRAECLI_SESSION_INBOX": filepath.Join(path+".artifacts", "inbox.d")}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	var data []byte
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, raw...)
		data = append(data, '\n')
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	id, detected := runtime.Local().DetectSession(func(key string) string { return env[key] })
	if id == "" || detected != agentType {
		t.Fatalf("session identity: %q, %q", id, detected)
	}
	return runtime.Candidate{ID: id, AgentType: agentType, Name: agentType, CWD: cwd, Title: title}
}
