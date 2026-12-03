package agentadapter

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestInterruptedCodexTurn(t *testing.T) {
	const thread = "11111111-1111-1111-1111-111111111111"
	const turn = "22222222-2222-2222-2222-222222222222"
	const otherTurn = "33333333-3333-3333-3333-333333333333"
	const cwd = "/workspace/project"
	event := func(kind, id, reason string) string {
		return fmt.Sprintf("{\"type\":\"event_msg\",\"payload\":{\"type\":%q,\"turn_id\":%q,\"reason\":%q}}\n", kind, id, reason)
	}
	start := event("task_started", turn, "")
	stop := event("turn_aborted", turn, "interrupted")
	for _, tc := range []struct {
		name, directory, events string
		want                    bool
	}{
		{"exact match", cwd, event("task_started", otherTurn, "") + event("task_complete", otherTurn, "") + start + stop, true},
		{"wrong directory", "/workspace/other", start + stop, false},
		{"unknown turn", cwd, event("task_started", otherTurn, "") + event("turn_aborted", otherTurn, "interrupted"), false},
		{"wrong reason", cwd, start + event("turn_aborted", turn, "replaced"), false},
		{"unconfirmed start", cwd, stop, false},
		{"incomplete record", cwd, start + stop[:len(stop)-1], false},
		{"successful first", cwd, start + event("task_complete", turn, "") + stop, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(home, 0700); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(home, "sessions", "2026", "12", "03")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "rollout-2026-12-03T12-00-00-"+thread+".jsonl")
			meta := fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q,\"cwd\":%q}}\n", thread, tc.directory)
			if err := os.WriteFile(path, []byte(meta+tc.events), 0600); err != nil {
				t.Fatal(err)
			}
			if got := InterruptedCodexTurn(t.Context(), home, cwd, thread, turn); got != tc.want {
				t.Fatalf("interruption=%t, want %t", got, tc.want)
			}
			if tc.want {
				duplicate := filepath.Join(dir, "rollout-2026-12-03T13-00-00-"+thread+".jsonl")
				if err := os.WriteFile(duplicate, []byte(meta+tc.events), 0600); err != nil {
					t.Fatal(err)
				}
				if InterruptedCodexTurn(t.Context(), home, cwd, thread, turn) {
					t.Fatal("ambiguous thread accepted")
				}
			}
		})
	}
}
