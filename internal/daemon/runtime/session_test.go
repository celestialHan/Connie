package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"connie/internal/daemon/runtime/adapter"
)

type testSession struct {
	adapter.Session
	done chan struct{}
}

func (s *testSession) Done() <-chan struct{} { return s.done }
func (s *testSession) Close()                { close(s.done) }

func TestServiceKeepsSessionsIndependent(t *testing.T) {
	rt := Local()
	first := &Session{rpc: &testSession{done: make(chan struct{})}, cwd: "/first", write: true}
	second := &Session{rpc: &testSession{done: make(chan struct{})}, cwd: "/second", write: true}
	defer rt.CloseSession(second)
	if _, err := rt.StartTurn(t.Context(), first, "thread", "test", second.cwd); err != ErrBinding {
		t.Fatal("accepted a different workspace", err)
	}
	exited := rt.WatchSessionExit(first)
	rt.CloseSession(first)
	select {
	case <-exited:
	default:
		t.Fatal("closed session did not notify its watcher")
	}
	select {
	case <-rt.WatchSessionExit(second):
		t.Fatal("closing one session stopped its peer")
	default:
	}
}

func TestReadOnlyMCPRequiresDisabledEntry(t *testing.T) {
	allowed := map[string]any{"fixture": map[string]string{"command": "local"}}
	enabled := map[string]json.RawMessage{"fixture": json.RawMessage(`{"enabled":true}`)}
	disabled := map[string]json.RawMessage{"fixture": json.RawMessage(`{"enabled":false}`)}
	if validServers(enabled, allowed, false) || !validServers(disabled, allowed, false) || validServers(enabled, nil, true) || !validServers(enabled, allowed, true) || validServers(disabled, allowed, true) {
		t.Fatal("unexpected MCP policy")
	}
}

func TestCodexThreadNameSkipsTitleAfterOverlongLine(t *testing.T) {
	dir := t.TempDir()
	const want = "应被读到的标题"
	index := `{"id":"native","thread_name":"旧标题"}` + "\n" +
		`{"id":"native","thread_name":"` + strings.Repeat("x", 70_000) + `"}` + "\n" +
		`{"id":"native","thread_name":"` + want + `"}`
	if err := os.WriteFile(filepath.Join(dir, "session_index.jsonl"), []byte(index), 0600); err != nil {
		t.Fatal(err)
	}
	if got := Local().ReadThreadTitle(dir, "native"); got != want {
		t.Fatalf("ReadThreadTitle = %q, want %q", got, want)
	}
}

func TestNativeNotificationSubscriptions(t *testing.T) {
	for _, test := range []struct {
		method, raw       string
		finalOnly, stream bool
	}{
		{method: "turn/completed", finalOnly: true, stream: true},
		{method: "turn/started"},
		{method: "item/completed", raw: `{"item":{"type":"agentMessage","phase":"final_answer"}}`, finalOnly: true, stream: true},
		{method: "item/completed", raw: `{"item":{"type":"agentMessage","phase":"commentary"}}`},
		{method: "item/completed", raw: `{"item":{"type":"commandExecution"}}`},
		{method: "item/started", stream: true},
		{method: "item/agentMessage/delta", stream: true},
		{method: "item/commandExecution/outputDelta"},
		{method: "thread/tokenUsage/updated"},
	} {
		raw := json.RawMessage(test.raw)
		if got := acceptNativeNotification(false, test.method, raw); got != test.finalOnly {
			t.Errorf("Final only %s %s: accepted %t, want %t", test.method, raw, got, test.finalOnly)
		}
		if got := acceptNativeNotification(true, test.method, raw); got != test.stream {
			t.Errorf("Stream %s %s: accepted %t, want %t", test.method, raw, got, test.stream)
		}
	}
}

func TestNotificationTranslation(t *testing.T) {
	var got []Event
	sink := Notifications{StreamText: true, Handle: func(e Event) { got = append(got, e) }}.native()
	for _, frame := range []struct{ method, body string }{
		{"item/started", `{"threadId":"th","turnId":"t","item":{"type":"agentMessage","phase":"commentary"}}`},
		{"item/agentMessage/delta", `{"threadId":"th","turnId":"t","itemId":"i","delta":"text"}`},
		{"item/completed", `{"threadId":"th","turnId":"t","item":{"type":"agentMessage","phase":"commentary","text":"ignored"}}`},
		{"item/completed", `{"threadId":"th","turnId":"t","item":{"type":"agentMessage","phase":"final_answer","text":"answer"}}`},
		{"turn/completed", `{"threadId":"th","turn":{"id":"t","status":"unknown"}}`},
		{"turn/completed", `{"threadId":"th","turn":{"id":"t","status":"completed"}}`},
		{"turn/completed", `{"threadId":"th","turn":{"id":"u","status":"interrupted"}}`},
	} {
		raw := json.RawMessage(frame.body)
		if sink.Accept(frame.method, raw) {
			sink.Handle(frame.method, raw)
		}
	}
	want := []Event{
		{Kind: ItemStarted, ThreadID: "th", TurnID: "t", Commentary: true, ResetText: true},
		{Kind: TextDelta, ThreadID: "th", TurnID: "t", ItemID: "i", Text: "text"},
		{Kind: FinalAnswer, ThreadID: "th", TurnID: "t", Text: "answer"},
		{Kind: TurnCompleted, ThreadID: "th", TurnID: "t", State: "succeeded"},
		{Kind: TurnCompleted, ThreadID: "th", TurnID: "u", State: "cancelled"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %+v, want %+v", got, want)
	}
}
