package localsession

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestDiscoverMatchesNativeAgentEnvironment(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const native = "01900000-0000-4000-a000-000012345678"
	cwd := filepath.Join(home, "sample-project")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	want := make(map[string]string)
	rollout := "rollout-2026-12-01T12-00-00-" + native + ".jsonl"
	for _, provider := range []struct {
		tool, path string
		env        map[string]string
		row        map[string]any
	}{
		{"codex", filepath.Join(".codex", "sessions", "2026", "12", "01", rollout),
			map[string]string{"CODEX_THREAD_ID": native},
			map[string]any{"type": "session_meta", "payload": map[string]string{"id": native, "cwd": cwd}}},
		{"claude_code", filepath.Join(".claude", "projects", "stored-project", native+".jsonl"),
			map[string]string{"CLAUDE_CODE_SESSION_ID": native},
			map[string]any{"type": "user", "sessionId": native, "cwd": cwd,
				"message": map[string]string{"content": "Review the release plan"}}},
		{"trae", filepath.Join(".trae", "cli", "sessions", "2026", "12", "01", rollout),
			map[string]string{"TRAECLI_SESSION_INBOX": filepath.Join(home, rollout+".artifacts", "inbox.d"),
				"CODEX_THREAD_ID": "01900000-0000-4000-a000-000000000001"},
			map[string]any{"type": "session_meta", "payload": map[string]string{"id": native, "cwd": cwd}}},
	} {
		id, tool := FromEnvironment(func(key string) string { return provider.env[key] })
		if id == "" || tool != provider.tool {
			t.Fatalf("environment identity: %q %q", id, tool)
		}
		want[id] = tool
		path := filepath.Join(home, provider.path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(provider.row)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for dir, name := range map[string]string{".codex": "Resolve sync conflict", ".trae/cli": "Review TRAE setup"} {
		index := filepath.Join(home, dir, "session_index.jsonl")
		row, err := json.Marshal(map[string]string{"id": native, "thread_name": name})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(index, append(row, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	titles := map[string]string{"codex": "Resolve sync conflict", "claude_code": "Review the release plan", "trae": "Review TRAE setup"}
	got := make(map[string]string)
	for _, item := range Discover(t.Context(), home, "", "", "") {
		if item.CWD != cwd || item.Name != "sample-project · 12345678" || item.Title != titles[item.Tool] ||
			item.Directory != "sample-project" {
			t.Fatalf("session details: %+v", item)
		}
		got[item.ID] = item.Tool
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("discovery does not match Agent environments: got %v want %v", got, want)
	}
}

func TestDiscoverReservesSpaceForOtherProviders(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(dir, filename string, value any, updated time.Time) {
		t.Helper()
		path := filepath.Join(home, dir, filename)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, updated, updated); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	for n := range MaxCandidates + 5 {
		native := fmt.Sprintf("01900000-0000-4000-a000-%012d", n)
		write(".codex/sessions/2026/12/01", "rollout-"+native+".jsonl",
			map[string]any{"type": "session_meta", "payload": map[string]string{"id": native, "cwd": home}}, now)
	}
	const claude = "01900000-0000-4000-a000-000000000099"
	write(".claude/projects/project", claude+".jsonl",
		map[string]string{"type": "user", "sessionId": claude, "cwd": home}, now.Add(-time.Hour))
	const trae = "01900000-0000-4000-a000-000000000100"
	write(".trae/cli/sessions/2026/12/01", "rollout-"+trae+".jsonl",
		map[string]any{"type": "session_meta", "payload": map[string]string{"id": trae, "cwd": home}}, now.Add(-time.Hour))
	results := Discover(t.Context(), home, "", "", "")
	counts := make(map[string]int)
	for _, item := range results {
		counts[item.Tool]++
	}
	if len(results) != MaxCandidates || counts["claude_code"] != 1 || counts["trae"] != 1 {
		t.Fatalf("session picker excluded less recent providers: %v", counts)
	}
}
