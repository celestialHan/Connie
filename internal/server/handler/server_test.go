package handler

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/model"
	mockservice "connie/internal/server/service/mock"
)

type testServer struct {
	t                           *testing.T
	app                         *Server
	config                      Config
	opts                        Options
	db, dir, messageAttachments string
}

func newTestServer(t *testing.T, d Envelope, gate bool, options Options) *testServer {
	t.Helper()
	p := d.Payload
	src := Object{
		"message_ref": wirejson.Str(wirejson.Obj(p, "source"), "message_ref"), "initiator": p["initiator"],
		"authorization_ref": p["authorization_ref"], "target": p["target"], "content_hash": p["content_hash"],
		"reply_ref": "original-reply", "confirmation_required": gate, "allow_cancel": true, "reply_outcome": "unknown",
	}
	cfg, err := ParseConfig(wirejson.JSONBytes(Object{
		"mock": true, "fixture_bearer": "fixture",
		"executors": []Object{{"executor_id": "pc-1", "bearer": "executor", "agent_ids": []string{"codex-1"}},
			{"executor_id": "pc-2", "bearer": "outsider", "agent_ids": []string{"codex-1"}}},
		"mock_sources": []Object{src}, "confirmation_ttl_seconds": 1,
		"artifact_media_types": []string{"text/plain"},
		"input_seeds":          []Object{{"artifact_id": "seed", "type": "text/plain", "bytes_base64": "YWJj"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	r := &testServer{t: t, config: cfg, opts: options, db: filepath.Join(work, "server.db"), dir: filepath.Join(work, "artifacts"), messageAttachments: filepath.Join(work, "message-attachments")}
	r.reopen()
	t.Cleanup(func() { r.app.Close() })
	return r
}

func (r *testServer) reopen() {
	r.t.Helper()
	if r.app != nil {
		if err := r.app.Close(); err != nil {
			r.t.Fatal(err)
		}
	}
	app, err := Open(r.config, r.db, r.dir, r.messageAttachments, r.opts)
	if err != nil {
		r.t.Fatal(err)
	}
	r.app = app
}

func (r *testServer) request(method, path, token, media string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if method == http.MethodPost && strings.HasPrefix(path, "/v1/collab/workbench/") {
		req.Host = "127.0.0.1"
		req.Header.Set("Origin", "http://"+req.Host)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if media != "" {
		req.Header.Set("Content-Type", media)
	}
	w := httptest.NewRecorder()
	r.app.ServeHTTP(w, req)
	return w
}
func (r *testServer) expect(w *httptest.ResponseRecorder, code int) {
	r.t.Helper()
	if w.Code != code || w.Header().Get("Cache-Control") != "no-store" || (code == 204 && w.Body.Len() != 0) {
		r.t.Fatalf("expected %d, got %d %s", code, w.Code, w.Body.String())
	}
}
func (r *testServer) post(path, token string, e Envelope, code int) *httptest.ResponseRecorder {
	r.t.Helper()
	w := r.request(http.MethodPost, path, token, "application/json; charset=UTF-8", wirejson.JSONBytes(e))
	r.expect(w, code)
	return w
}
func (r *testServer) ingress(e Envelope, code int) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.post("/fixture/feishu", "fixture", e, code)
}
func (r *testServer) poll(want ...string) {
	r.t.Helper()
	w := r.request(http.MethodGet, "/v1/poll?executor_id=pc-1&agent_id=codex-1", "executor", "", nil)
	r.expect(w, 200)
	var body struct{ Messages []Envelope }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Messages == nil || len(body.Messages) != len(want) {
		r.t.Fatalf("bad poll %s, err=%v", w.Body.String(), err)
	}
	for i, k := range want {
		if body.Messages[i].Type != k {
			r.t.Fatalf("unexpected poll: %s", w.Body.String())
		}
	}
}
func decodeTaskView(t *testing.T, w *httptest.ResponseRecorder) mockservice.TaskView {
	t.Helper()
	var view mockservice.TaskView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view
}
func message(d Envelope, kind, key string, fields Object) Envelope {
	p := Object{"task_id": d.Payload["task_id"], "content_hash": d.Payload["content_hash"], "idempotency_key": key}
	for k, v := range fields {
		p[k] = v
	}
	return Envelope{Version: 1, Type: kind, MessageID: "msg-" + key, Payload: p}
}
func callback(d Envelope, v mockservice.TaskView, key, decision string) Envelope {
	p := d.Payload
	return message(d, "confirmation", key, Object{
		"source": p["source"], "initiator": p["initiator"], "authorization_ref": p["authorization_ref"], "target": p["target"],
		"decision": decision, "expires_at": *v.Confirmation.ExpiresAt, "binding_hash": *v.Confirmation.BindingHash,
	})
}
func cancelMessage(d Envelope, key string) Envelope {
	return message(d, "cancel_request", key, Object{"target": d.Payload["target"], "reason": "fixture cancellation"})
}
func accepted(d Envelope) Envelope {
	return message(d, "status", "accepted", Object{"event_seq": 1, "execution_state": "accepted"})
}

func TestFixtureAuthorizationAndGate(t *testing.T) {
	for _, decision := range []string{"approve", "deny", "expire", "cancel"} {
		t.Run(decision, func(t *testing.T) {
			d := fixtureEnvelope(t, "msg-dispatch-2")
			now := time.UnixMilli(1780000000000)
			r := newTestServer(t, d, true, Options{Now: func() time.Time { return now }})
			r.post("/fixture/feishu", "executor", d, 401)
			bad := fixtureEnvelope(t, "msg-dispatch-2")
			bad.Payload["authorization_ref"] = "forged"
			r.ingress(bad, 403)
			view := decodeTaskView(t, r.ingress(d, 200))
			if view.Confirmation.State != "pending" || *view.Confirmation.ExpiresAt != now.Add(time.Second).UnixMilli() {
				t.Fatalf("invalid gate %+v", view)
			}
			r.poll()
			r.post("/v1/events", "executor", accepted(d), 409)
			other := fixtureEnvelope(t, "msg-dispatch-2")
			other.Payload["task_id"] = "rebound"
			r.ingress(other, 409)
			r.expect(r.request("GET", "/v1/poll?executor_id=pc-1&agent_id=codex-1", "fixture", "", nil), 401)
			r.expect(r.request("GET", "/v1/poll?executor_id=pc-1&agent_id=codex-1", "outsider", "", nil), 403)
			r.expect(r.request("GET", "/v1/poll?executor_id=pc-1&agent_id=codex-1&agent_id=codex-1", "executor", "", nil), 400)
			bad = callback(d, view, "bad", "approve")
			bad.Payload["binding_hash"] = strings.Repeat("0", 64)
			r.ingress(bad, 409)
			switch decision {
			case "expire":
				now = now.Add(time.Second)
				r.ingress(callback(d, view, "gate", "approve"), 410)
				now = now.Add(-time.Second)
				r.reopen()
				v := decodeTaskView(t, r.request("GET", "/fixture/tasks/task-2", "fixture", "", nil))
				if v.Confirmation.State != "expired" {
					t.Fatal("gate failed to expire")
				}
				r.ingress(callback(d, view, "gate", "approve"), 410)
				r.poll()
			case "cancel":
				r.ingress(cancelMessage(d, "cancel"), 200)
				r.ingress(callback(d, view, "gate", "approve"), 409)
				r.poll()
			default:
				e := callback(d, view, "gate", decision)
				got := decodeTaskView(t, r.ingress(e, 200))
				if got.Confirmation.State != decision {
					t.Fatalf("confirmation=%s", got.Confirmation.State)
				}
				now = now.Add(2 * time.Second)
				r.reopen()
				r.ingress(e, 200)
				other := "approve"
				if decision == "approve" {
					other = "deny"
				}
				r.ingress(callback(d, view, "other", other), 409)
				if decision == "approve" {
					r.poll("dispatch")
				} else {
					r.poll()
				}
			}
		})
	}
}

type countingSender struct{ calls int }

func (s *countingSender) Outcome(src model.Source, result Envelope) string {
	s.calls++
	return (mockservice.MockSender{}).Outcome(src, result)
}

func TestEventsCancelRaceAndRestart(t *testing.T) {
	d := fixtureEnvelope(t, "msg-dispatch-2")
	sender := &countingSender{}
	r := newTestServer(t, d, false, Options{Sender: sender})
	r.ingress(d, 200)
	event := func(e Envelope, code int) *httptest.ResponseRecorder {
		return r.post("/v1/events", "executor", e, code)
	}
	r.post("/v1/events", "outsider", accepted(d), 403)
	r.ingress(cancelMessage(d, "cancel"), 200)
	r.poll("dispatch", "cancel_request")
	running := message(d, "status", "running", Object{"event_seq": 2, "execution_state": "running", "evidence": "turn_started", "threadId": "thread", "turnId": "turn"})
	event(running, 409)
	event(accepted(d), 200)
	r.poll("cancel_request")
	event(running, 200)
	result := message(d, "result", "result", Object{
		"event_seq": 3, "execution_state": "succeeded", "evidence": "completed", "threadId": "thread", "turnId": "turn",
		"summary": "done", "artifact_ids": []string{},
	})
	syncHint := message(d, "sync", "sync", Object{
		"event_seq": 3, "last_event_seq": 2, "execution_state": "succeeded", "threadId": "thread", "turnId": "turn", "result_ref": "result",
	})
	if w := event(syncHint, 200); w.Body.String() != `{"last_event_seq":2}` {
		t.Fatal(w.Body.String())
	}
	r.poll("cancel_request")

	var wg sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, 2)
	for _, in := range []struct {
		path, token string
		e           Envelope
	}{
		{"/fixture/feishu", "fixture", cancelMessage(d, "second-cancel")},
		{"/v1/events", "executor", result},
	} {
		wg.Go(func() {
			responses <- r.request("POST", in.path, in.token, "application/json", wirejson.JSONBytes(in.e))
		})
	}
	wg.Wait()
	close(responses)
	for w := range responses {
		r.expect(w, 200)
	}
	r.poll()
	r.reopen()
	result.MessageID = "new-transport-hop"
	event(result, 200)
	event(syncHint, 200)
	if w := event(accepted(d), 200); w.Body.String() != `{"last_event_seq":3}` {
		t.Fatal(w.Body.String())
	}
	conflicting := message(d, "status", "running", Object{"event_seq": 2, "execution_state": "unknown"})
	event(conflicting, 409)
	forged := message(d, "sync", "wrong", Object{
		"event_seq": 3, "last_event_seq": 3, "execution_state": "succeeded", "threadId": "thread", "turnId": "turn", "result_ref": "wrong",
	})
	event(forged, 409)
	v := decodeTaskView(t, r.request("GET", "/fixture/tasks/task-2", "fixture", "", nil))
	if sender.calls != 1 || v.Reply.State != "unknown" || v.Reply.ReplyRef != "original-reply" || *v.Reply.ResultRef != "result" || *v.ExecutionState != "succeeded" || !v.CancelRequested {
		t.Fatalf("reply or execution lost across restart: %+v, calls=%d", v, sender.calls)
	}
}

func TestArtifactsVerifiedAndImmutable(t *testing.T) {
	d := fixtureEnvelope(t, "msg-dispatch-2")
	contents := []byte("abc")
	sum := sha256.Sum256(contents)
	hash := hex.EncodeToString(sum[:])
	d.Payload["input_artifacts"] = []any{Object{"artifact_id": "seed", "hash": hash}}
	d.Payload["content_hash"] = model.DispatchHash(d.Payload)
	r := newTestServer(t, d, false, Options{})
	r.ingress(d, 200)
	seed := r.request("GET", "/v1/artifacts/task-2/seed", "executor", "", nil)
	r.expect(seed, 200)
	if seed.Body.String() != "abc" {
		t.Fatal(seed.Body.String())
	}
	r.post("/v1/events", "executor", accepted(d), 200)
	path := "/v1/artifacts/task-2/%2E%2E%2Funsafe"
	id := "../unsafe"
	result := message(d, "result", "result", Object{
		"event_seq": 2, "execution_state": "succeeded", "evidence": "completed", "threadId": "thread", "turnId": "turn",
		"summary": "output", "artifact_ids": []string{id},
	})
	r.post("/v1/events", "executor", result, 409)
	manifest := func(key, hash, media string) Envelope {
		return message(d, "artifact_manifest", key, Object{"artifact_id": id, "hash": hash, "type": media, "size": 3, "local_ref": "/private/pc/path"})
	}
	r.post("/v1/artifacts/manifest", "outsider", manifest("out", hash, "text/plain"), 403)
	r.post("/v1/artifacts/manifest", "executor", manifest("out", hash, "application/json"), 415)
	r.post("/v1/artifacts/manifest", "executor", manifest("out", hash, "text/plain"), 204)
	r.post("/v1/artifacts/manifest", "executor", manifest("diff", strings.Repeat("0", 64), "text/plain"), 409)
	r.expect(r.request("GET", path, "executor", "", nil), 404)
	r.expect(r.request("PUT", path, "executor", "application/octet-stream", []byte("ab")), 422)
	r.expect(r.request("PUT", path, "executor", "application/octet-stream", []byte("xyz")), 422)
	r.expect(r.request("GET", path, "executor", "", nil), 404)
	var uploads sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		uploads.Go(func() {
			responses <- r.request("PUT", path, "executor", "application/octet-stream", contents)
		})
	}
	uploads.Wait()
	close(responses)
	for response := range responses {
		r.expect(response, 204)
	}
	entries, err := os.ReadDir(r.dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected one seed and one published copy: %v, %v", entries, err)
	}
	r.reopen()
	r.expect(r.request("PUT", path, "executor", "application/octet-stream", []byte("xyz")), 422)
	r.expect(r.request("PUT", path, "executor", "application/octet-stream", contents), 204)
	got := r.request("GET", path, "executor", "", nil)
	r.expect(got, 200)
	if got.Body.String() != "abc" || got.Header().Get("Content-Type") != "text/plain" || got.Header().Get("Content-Length") != "3" {
		t.Fatal(fmt.Sprint(got))
	}
	r.post("/v1/events", "executor", result, 200)
	for _, entry := range entries {
		if err := os.Remove(filepath.Join(r.dir, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	r.reopen()
	r.expect(r.request("GET", path, "executor", "", nil), 404)
	r.expect(r.request("PUT", path, "executor", "application/octet-stream", contents), 204)
	r.expect(r.request("GET", path, "executor", "", nil), 200)
}

func TestVerifiedArtifactQuota(t *testing.T) {
	d := fixtureEnvelope(t, "msg-dispatch-2")
	var logs bytes.Buffer
	r := newTestServer(t, d, false, Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	r.ingress(d, 200)
	block := make([]byte, model.MaxArtifact)
	checksum := sha256.Sum256(block)
	for index, want := range []int{204, 204, 413} {
		id := fmt.Sprintf("quota-%d", index)
		e := message(d, "artifact_manifest", id, Object{
			"artifact_id": id, "hash": hex.EncodeToString(checksum[:]), "size": len(block),
			"type": "text/plain", "local_ref": id,
		})
		r.post("/v1/artifacts/manifest", "executor", e, 204)
		path := "/v1/artifacts/task-2/" + id
		r.expect(r.request("PUT", path, "executor", "application/octet-stream", block), want)
		if want == 413 {
			r.expect(r.request("GET", path, "executor", "", nil), 404)
		}
	}
	r.expect(r.request("PUT", "/v1/artifacts/task-2/quota-0", "executor", "application/octet-stream", block), 204)
	requireLog(t, &logs, Object{"msg": "artifact_upload.rejected", "reason": "artifact_quota_exceeded", "task_id_hash": logFingerprint("task-2")})
}

func TestRevokedStartAcceptsMatchingResultAfterRestart(t *testing.T) {
	d := fixtureEnvelope(t, "msg-dispatch-2")
	sender := &countingSender{}
	r := newTestServer(t, d, false, Options{Sender: sender})
	r.ingress(d, 200)
	post := func(e Envelope, code int) { r.post("/v1/events", "executor", e, code) }
	post(accepted(d), 200)
	cancelled := message(d, "status", "revoked", Object{
		"event_seq": 2, "execution_state": "cancelled", "evidence": "start_revoked",
	})
	post(cancelled, 409)
	r.ingress(cancelMessage(d, "cancel"), 200)
	post(cancelled, 200)
	r.poll()
	result := message(d, "result", "cancel-result", Object{
		"event_seq": 3, "execution_state": "cancelled", "evidence": "start_revoked",
		"summary": "start revoked", "artifact_ids": []string{},
	})
	readView := func() mockservice.TaskView {
		w := r.request("GET", "/fixture/tasks/task-2", "fixture", "", nil)
		r.expect(w, 200)
		return decodeTaskView(t, w)
	}
	rejectMismatches := func(phase string) {
		for _, tc := range []struct {
			name, code string
			status     int
			fields     Object
		}{
			{"hash", "hash_conflict", 409, Object{"content_hash": strings.Repeat("0", 64)}},
			{"evidence", "conflict", 409, Object{"evidence": "interrupted", "threadId": "unexpected-thread", "turnId": "unexpected-turn"}},
			{"thread", "conflict", 409, Object{"threadId": "unexpected-thread"}},
			{"turn", "invalid_request", 400, Object{"threadId": "unexpected-thread", "turnId": "unexpected-turn"}},
		} {
			bad := message(d, "result", "cancel-result", result.Payload)
			for key, value := range tc.fields {
				bad.Payload[key] = value
			}
			w := r.request("POST", "/v1/events", "executor", "application/json", wirejson.JSONBytes(bad))
			var body struct{ Code string }
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != tc.status || body.Code != tc.code {
				t.Fatalf("%s %s: want %d %s, got %d %s (%v)", phase, tc.name, tc.status, tc.code, w.Code, w.Body.String(), err)
			}
		}
		post(message(d, "sync", "wrong-mapping", Object{
			"event_seq": 2, "last_event_seq": 2, "execution_state": "cancelled", "threadId": "unexpected-thread",
		}), 409)
		view := readView()
		if view.LastEventSeq != 2 || !view.CancelRequested || view.ExecutionState == nil || *view.ExecutionState != "cancelled" ||
			view.Result != nil || view.Reply.State != "none" || view.Reply.ResultRef != nil || sender.calls != 0 {
			t.Fatalf("%s: rejection changed the persisted outcome: %+v, calls %d", phase, view, sender.calls)
		}
	}
	rejectMismatches("before reopen")
	r.reopen()
	rejectMismatches("after reopen")
	checkResultAck := func() {
		w := r.post("/v1/events", "executor", result, 200)
		if w.Body.String() != `{"last_event_seq":3}` || sender.calls != 1 {
			t.Fatalf("unexpected result ack %s, sender calls %d", w.Body.String(), sender.calls)
		}
	}
	checkResultAck()
	checkResultAck()
	r.reopen()
	checkResultAck()
	view := readView()
	if view.LastEventSeq != 3 || !view.CancelRequested || view.ExecutionState == nil || *view.ExecutionState != "cancelled" ||
		view.Result == nil || !bytes.Equal(wirejson.JSONBytes(view.Result), wirejson.JSONBytes(result)) ||
		view.Reply.State != "unknown" || view.Reply.ReplyRef != "original-reply" ||
		view.Reply.ResultRef == nil || *view.Reply.ResultRef != "cancel-result" || sender.calls != 1 {
		t.Fatalf("cancel/result replay changed the persisted outcome: %+v, calls %d", view, sender.calls)
	}
}

func TestUnknownRemainsUnresolvedAcrossRestartAndSync(t *testing.T) {
	d := fixtureEnvelope(t, "msg-dispatch-2")
	r := newTestServer(t, d, false, Options{})
	r.ingress(d, 200)
	r.post("/v1/events", "executor", accepted(d), 200)
	unknown := message(d, "status", "uncertain", Object{
		"event_seq": 2, "execution_state": "unknown",
		"error": Object{"code": "adapter_specific", "message": "start response lost"},
	})
	r.post("/v1/events", "executor", unknown, 200)
	r.reopen()
	r.post("/v1/events", "executor", unknown, 200)
	r.poll()
	hint := message(d, "sync", "hint", Object{
		"event_seq": 3, "last_event_seq": 2, "execution_state": "succeeded", "threadId": "thread",
		"turnId": "turn", "result_ref": "later-result",
	})
	w := r.post("/v1/events", "executor", hint, 200)
	if w.Body.String() != `{"last_event_seq":2}` {
		t.Fatal(w.Body.String())
	}
	r.ingress(cancelMessage(d, "cancel"), 200)
	r.poll("cancel_request")
	r.reopen()
	view := decodeTaskView(t, r.request("GET", "/fixture/tasks/task-2", "fixture", "", nil))
	if view.LastEventSeq != 2 || view.ExecutionState == nil || *view.ExecutionState != "unknown" ||
		!view.CancelRequested || view.Result != nil || view.Reply.State != "none" {
		t.Fatalf("unknown execution was resolved without evidence: %+v", view)
	}
}

func TestProductionModeCannotAccessPersistedMockTask(t *testing.T) {
	d := fixtureEnvelope(t, "msg-dispatch-2")
	sum := sha256.Sum256([]byte("abc"))
	d.Payload["input_artifacts"] = []any{Object{"artifact_id": "seed", "hash": hex.EncodeToString(sum[:])}}
	d.Payload["content_hash"] = model.DispatchHash(d.Payload)
	r := newTestServer(t, d, false, Options{})
	r.ingress(d, 200)
	r.expect(r.request("GET", "/v1/artifacts/task-2/seed", "executor", "", nil), 200)
	r.config.mock = false
	r.reopen()
	r.ingress(d, 404)
	r.expect(r.request("GET", "/v1/poll?executor_id=pc-1&agent_id=codex-1", "executor", "", nil), 404)
	r.post("/v1/events", "executor", accepted(d), 404)
	r.expect(r.request("GET", "/v1/artifacts/task-2/seed", "executor", "", nil), 404)
	r.expect(r.request("PUT", "/v1/artifacts/task-2/seed", "executor", "application/octet-stream", []byte("abc")), 404)
	r.config.mock = true
	r.reopen()
	r.poll("dispatch")
}

func TestHealthChecksMessageAttachmentsDirectory(t *testing.T) {
	r := newTestServer(t, fixtureEnvelope(t, "msg-dispatch-2"), false, Options{})
	r.expect(r.request("GET", "/healthz", "", "", nil), 200)
	// A regular file at the directory path prevents a probe even when run as root.
	if err := os.Remove(r.app.messageAttachments.Dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.app.messageAttachments.Dir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	r.expect(r.request("GET", "/healthz", "", "", nil), 503)
}
