package handler

import (
	"encoding/json"
	"os"
	"testing"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/model"
	mockservice "connie/internal/server/service/mock"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../../tests/fixtures/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type messageFixture struct {
	Valid   bool
	Message json.RawMessage
}

func fixtureMessages(t *testing.T) []messageFixture {
	t.Helper()
	var messages []messageFixture
	if err := json.Unmarshal(readFixture(t, "messages.json"), &messages); err != nil {
		t.Fatal(err)
	}
	return messages
}

func fixtureEnvelope(t *testing.T, messageID string) Envelope {
	t.Helper()
	for _, m := range fixtureMessages(t) {
		if m.Valid {
			e, err := model.DecodeEnvelope(m.Message)
			if err != nil {
				t.Fatal(err)
			}
			if e.MessageID == messageID {
				return e
			}
		}
	}
	t.Fatalf("missing fixture %s", messageID)
	return Envelope{}
}

func TestStrictRawJSON(t *testing.T) {
	bad := []string{
		"\xef\xbb\xbf{}", "\"\xff\"", `{"id":1,"\u0069d":2}`,
		`{"nested":[{"x":1,"x":2}]}`, `"\ud800"`, `"\udc00"`,
		`"\ud800\u0041"`, `"\udc00\ud800"`, `"\ud800\\udc00"`,
		"-0", "-1", "1.0", "1e0", "1E+1", "01", "9007199254740992", "{} []",
	}
	for _, raw := range bad {
		if _, err := wirejson.Decode([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, raw := range []string{`"\ud83e\uddea"`, `"\\ud800"`, `"�"`, "0", "9007199254740991"} {
		if _, err := wirejson.Decode([]byte(raw)); err != nil {
			t.Errorf("rejected %q: %v", raw, err)
		}
	}
	if _, err := model.DecodeEnvelope([]byte(`{"version":2}`)); err != model.UnsupportedVersion {
		t.Fatalf("version error = %v", err)
	}
}

func TestTaskMappingAndEvidence(t *testing.T) {
	dispatch := fixtureEnvelope(t, "msg-dispatch-2")
	task := mockservice.Task{View: mockservice.TaskView{Dispatch: dispatch}}
	base := Object{"execution_state": "accepted"}
	if err := task.Transition(Envelope{Type: "status", Payload: base}); err != nil {
		t.Fatal(err)
	}
	base = Object{"execution_state": "unknown", "error": Object{"code": "turn_failed", "message": "no evidence"}}
	if err := task.Transition(Envelope{Type: "status", Payload: base}); err != nil || mockservice.Terminal(task.State()) {
		t.Fatalf("error-only status must remain unknown, err=%v", err)
	}
	task.View.CancelRequested = true
	revoked := Envelope{Type: "result", Payload: Object{"execution_state": "cancelled", "evidence": "start_revoked"}}
	if err := task.Transition(revoked); err != conflict {
		t.Fatalf("ambiguous start cannot be revoked: %v", err)
	}
	running := Envelope{Type: "status", Payload: Object{"execution_state": "running", "evidence": "turn_started", "threadId": "thread", "turnId": "turn"}}
	if err := task.Transition(running); err != nil {
		t.Fatal(err)
	}
	result := Envelope{Type: "result", Payload: Object{"execution_state": "succeeded", "evidence": "completed", "threadId": "thread", "turnId": "different"}}
	if err := task.Transition(result); err != conflict {
		t.Fatalf("accepted mismatched turn: %v", err)
	}
	result.Payload["turnId"] = "turn"
	if err := task.Transition(result); err != nil || task.State() != "succeeded" {
		t.Fatalf("completion evidence lost to cancellation: %v", err)
	}
}
