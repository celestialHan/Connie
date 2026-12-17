package agentadapter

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
	filtered := DiscoverFiltered(t.Context(), home, "", "", "", &CodexAccess{Disabled: true})
	if len(filtered) != 2 || filtered[0].Tool == "codex" || filtered[1].Tool == "codex" {
		t.Fatal("Codex history filter ignored")
	}
	titles := map[string]string{"codex": "Resolve sync conflict", "claude_code": "Review the release plan", "trae": "Review TRAE setup"}
	check := func(t *testing.T, codex, claude, trae string) {
		t.Helper()
		got := make(map[string]string)
		for _, item := range Discover(t.Context(), home, codex, claude, trae) {
			if item.CWD != cwd || item.Name != "sample-project · 12345678" || item.Title != titles[item.Tool] ||
				item.Directory != "sample-project" {
				t.Fatalf("session details: %+v", item)
			}
			got[item.ID] = item.Tool
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("discovery does not match Agent environments: got %v want %v", got, want)
		}
		logical := logicalID("codex", native)
		threads := CodexThreads(t.Context(), CodexHome(home, codex), map[string]string{logical: cwd, native: cwd})
		if threads[logical] != native || len(threads) != 1 {
			t.Fatalf("Codex reminder cannot resolve the discovered session: %v", threads)
		}
	}

	// A linked transcript below the session root must still be rejected.
	const external = "01900000-0000-4000-a000-000000000098"
	path := filepath.Join(home, "outside.jsonl")
	raw, err := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]string{"id": external, "cwd": cwd}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(home, ".codex", "sessions", "2026", "12", "01", "rollout-"+external+".jsonl")); err != nil {
		t.Fatal(err)
	}

	t.Run("real roots", func(t *testing.T) { check(t, "", "", "") })
	aliases := make([]string, 0, 3)
	for _, dir := range []string{".codex", ".claude", ".trae"} {
		root, actual := filepath.Join(home, dir), filepath.Join(home, dir+"[data]")
		if err := os.Rename(root, actual); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(actual, root); err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(home, dir+"-alias")
		if err := os.Symlink(root, alias); err != nil {
			t.Fatal(err)
		}
		aliases = append(aliases, alias)
	}
	t.Run("default roots as symlinks", func(t *testing.T) { check(t, "", "", "") })
	t.Run("configured roots as symlinks", func(t *testing.T) { check(t, aliases[0], aliases[1], aliases[2]) })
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

func TestDiscoverFiltersGuardianReviewsBeforeApplyingLimit(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, ".codex", "sessions", "2026", "12", "01")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for n := range MaxCandidates + 1 {
		native := fmt.Sprintf("01900000-0000-4000-a000-%012d", n)
		payload := map[string]any{"id": native, "cwd": home}
		updated := now
		switch n {
		case MaxCandidates:
			updated = now.Add(-time.Hour)
			index, err := json.Marshal(map[string]string{"id": native, "thread_name": "Guardian review"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".codex", "session_index.jsonl"), append(index, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
			payload["thread_source"] = "user"
		case 0:
			payload["source"] = map[string]any{"subagent": map[string]string{"other": "guardian"}}
		default:
			payload["thread_source"] = "guardian_review"
		}
		raw, err := json.Marshal(map[string]any{"type": "session_meta", "payload": payload})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, "rollout-"+native+".jsonl")
		if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, updated, updated); err != nil {
			t.Fatal(err)
		}
	}
	results := Discover(t.Context(), home, "", "", "")
	native := fmt.Sprintf("01900000-0000-4000-a000-%012d", MaxCandidates)
	if len(results) != 1 || results[0].ID != logicalID("codex", native) || results[0].Title != "Guardian review" {
		t.Fatalf("expected only the user-created session with the same title, got %+v", results)
	}
}
