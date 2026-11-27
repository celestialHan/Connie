package server

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("../tests/fixtures/contracts/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestFrozenHashVectors(t *testing.T) {
	value, err := decode(readFixture(t, "hash-vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	vectors := value.([]any)
	if len(vectors) != 4 {
		t.Fatalf("unexpected vector count %d", len(vectors))
	}
	for _, v := range vectors {
		entry := v.(Object)
		payload, projection := obj(entry, "payload"), list(entry, "projection")
		var canonicalBytes bytes.Buffer
		canonical(&canonicalBytes, projection)
		if hex.EncodeToString(canonicalBytes.Bytes()) != str(entry, "canonical_hex") {
			t.Fatalf("wrong canonical bytes for %v", payload)
		}
		want := str(entry, "sha256")
		var got string
		switch str(entry, "type") {
		case "dispatch":
			got = dispatchHash(payload)
		case "confirmation":
			got = confirmationHash(payload, num(payload, "expires_at"))
		default:
			t.Fatal("unsupported vector")
		}
		if want != got || canonicalHash(projection) != want {
			t.Fatalf("got %s, expected %s", got, want)
		}
	}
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
			e, err := decodeEnvelope(m.Message)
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

func TestFrozenMessageShapes(t *testing.T) {
	for i, m := range fixtureMessages(t) {
		_, err := decodeEnvelope(m.Message)
		if (err == nil) != m.Valid {
			t.Errorf("fixture %d validity=%v: %v", i, m.Valid, err)
		}
	}
}

func TestStrictRawJSON(t *testing.T) {
	bad := []string{
		"\xef\xbb\xbf{}", "\"\xff\"", `{"id":1,"\u0069d":2}`,
		`{"nested":[{"x":1,"x":2}]}`, `"\ud800"`, `"\udc00"`,
		`"\ud800\u0041"`, `"\udc00\ud800"`, `"\ud800\\udc00"`,
		"-0", "-1", "1.0", "1e0", "1E+1", "01", "9007199254740992", "{} []",
	}
	for _, raw := range bad {
		if _, err := decode([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, raw := range []string{`"\ud83e\uddea"`, `"\\ud800"`, `"�"`, "0", "9007199254740991"} {
		if _, err := decode([]byte(raw)); err != nil {
			t.Errorf("rejected %q: %v", raw, err)
		}
	}
	if _, err := decodeEnvelope([]byte(`{"version":2}`)); err != unsupportedVersion {
		t.Fatalf("version error = %v", err)
	}
}

func TestTaskMappingAndEvidence(t *testing.T) {
	dispatch := fixtureEnvelope(t, "msg-dispatch-2")
	task := task{View: taskView{Dispatch: dispatch}}
	base := Object{"execution_state": "accepted"}
	if err := task.transition(Envelope{Type: "status", Payload: base}); err != nil {
		t.Fatal(err)
	}
	base = Object{"execution_state": "unknown", "error": Object{"code": "turn_failed", "message": "no evidence"}}
	if err := task.transition(Envelope{Type: "status", Payload: base}); err != nil || terminal(task.state()) {
		t.Fatalf("error-only status must remain unknown, err=%v", err)
	}
	task.View.CancelRequested = true
	revoked := Envelope{Type: "result", Payload: Object{"execution_state": "cancelled", "evidence": "start_revoked"}}
	if err := task.transition(revoked); err != conflict {
		t.Fatalf("ambiguous start cannot be revoked: %v", err)
	}
	running := Envelope{Type: "status", Payload: Object{"execution_state": "running", "evidence": "turn_started", "threadId": "thread", "turnId": "turn"}}
	if err := task.transition(running); err != nil {
		t.Fatal(err)
	}
	result := Envelope{Type: "result", Payload: Object{"execution_state": "succeeded", "evidence": "completed", "threadId": "thread", "turnId": "different"}}
	if err := task.transition(result); err != conflict {
		t.Fatalf("accepted mismatched turn: %v", err)
	}
	result.Payload["turnId"] = "turn"
	if err := task.transition(result); err != nil || task.state() != "succeeded" {
		t.Fatalf("completion evidence lost to cancellation: %v", err)
	}
}
