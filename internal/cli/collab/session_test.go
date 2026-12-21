package collab

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"connie/internal/ipc"
)

func TestSessionRequest(t *testing.T) {
	for _, tc := range []struct {
		name       string
		options    map[string]string
		positional []string
		want       ipc.SessionRequest
	}{
		{"collab start", map[string]string{"project-name": "Project", "name": "Member", "tool": "codex"}, nil,
			ipc.SessionRequest{Operation: "collab start", ProjectName: "Project", Name: "Member", AgentType: "codex"}},
		{"claim", map[string]string{"session": "cs_test", "request-id": "stable"}, []string{"task-1"},
			ipc.SessionRequest{Operation: "claim", Session: "cs_test", Task: "task-1", RequestID: "stable"}},
		{"report", map[string]string{"task": "task-1", "outcome": "failed", "summary": "details"}, []string{"result"},
			ipc.SessionRequest{Operation: "report", Task: "task-1", Kind: "result", Outcome: "failed", Summary: "details"}},
		{"artifact add", map[string]string{"session": "cs_test"}, []string{"result.txt"},
			ipc.SessionRequest{Operation: "artifact add", Session: "cs_test", File: "result.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sessionRequest(Request{Name: tc.name, Options: tc.options, Positional: tc.positional}); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("request = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCooperativeAttachUsesCodexThreadName(t *testing.T) {
	for _, tc := range []struct {
		name, command, session, thread, explicit, want string
	}{
		{"attach", "attach", "cs_existing", "native", "", "项目审阅"},
		{"start", "collab start", "cs_existing", "native", "", "项目审阅"},
		{"explicit", "attach", "cs_existing", "native", "我的名称", "我的名称"},
		{"unrelated thread", "attach", "cs_existing", "other", "", ""},
		{"invalid title", "attach", "cs_existing", "invalid", "", ""},
		{"new unnamed session", "collab start", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			index := "{\"id\":\"native\",\"thread_name\":\"旧名称\"}\n" +
				"{\"id\":\"native\",\"thread_name\":\"项目审阅\"}\n" +
				"{\"id\":\"invalid\",\"thread_name\":\"invalid/title\"}\n"
			if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(index), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CODEX_HOME", home)
			t.Setenv("CODEX_THREAD_ID", tc.thread)
			t.Setenv("CONNIE_SESSION_ID", "")
			r := ipc.SessionRequest{Operation: tc.command, Session: tc.session, Name: tc.explicit}
			if err := prepareSession(&r); err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if r.Name != want || !filepath.IsAbs(r.CWD) || r.Session != tc.session {
				t.Fatalf("request: %+v, want name %q", r, want)
			}
		})
	}
}
