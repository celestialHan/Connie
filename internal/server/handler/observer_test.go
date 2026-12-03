package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/model"
	mockservice "connie/internal/server/service/mock"
)

const observerTestOrigin = "https://observer.example"
const observerTestCredential = "synthetic-observer-test-credential"

func observerTestPolicy(connected bool) *ObserverConfig {
	return &ObserverConfig{CredentialDigest: sha256.Sum256([]byte(observerTestCredential)),
		Origin: observerTestOrigin, Scope: ObserverProductionScope, ProductionConnected: connected}
}

func observerTestRequest(method, path, body string, cookie *http.Cookie) *http.Request {
	req := httptest.NewRequest(method, observerTestOrigin+"/observe/v1"+path, strings.NewReader(body))
	req.Header.Set("Origin", observerTestOrigin)
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func observerTestSend(r *testServer, req *http.Request, code int) *httptest.ResponseRecorder {
	r.t.Helper()
	w := httptest.NewRecorder()
	r.app.ServeHTTP(w, req)
	r.expect(w, code)
	return w
}

func observerTestLogin(r *testServer, previous *http.Cookie) *http.Cookie {
	r.t.Helper()
	w := observerTestSend(r, observerTestRequest("POST", "/session",
		`{"credential":"`+observerTestCredential+`"}`, previous), 200)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		r.t.Fatalf("expected one session cookie, got %d", len(cookies))
	}
	return cookies[0]
}

func observerTestExec(r *testServer, query string, args ...any) {
	r.t.Helper()
	if _, err := r.app.db.Exec(query, args...); err != nil {
		r.t.Fatal(err)
	}
}

func observerTestRow(r *testServer, id, kind, state string) {
	r.t.Helper()
	observerTestExec(r, "INSERT INTO task(id,source_ref,executor_id,agent_id,state,source_kind) VALUES(?,?,?,?,?,?)",
		[]byte(id), []byte("source-"+id), []byte("pc-1"), []byte("codex-1"), []byte(state), kind)
}

func observerTestState(r *testServer, id string) []byte {
	r.t.Helper()
	var raw []byte
	if err := r.app.db.QueryRow("SELECT state FROM task WHERE id=?", []byte(id)).Scan(&raw); err != nil {
		r.t.Fatal(err)
	}
	return raw
}

func TestObserverLegacySourceMigration(t *testing.T) {
	r := newTestServer(t, fixtureEnvelope(t, "msg-dispatch-2"), false, Options{})
	observerTestExec(r, "DROP INDEX task_source_kind_id")
	observerTestExec(r, "ALTER TABLE task DROP COLUMN source_kind")
	observerTestExec(r, "INSERT INTO task(id,source_ref,executor_id,agent_id,state) VALUES(?,?,?,?,?)",
		[]byte("old"), []byte("old-ref"), []byte("pc-1"), []byte("codex-1"), []byte("{}"))
	for range 2 {
		r.reopen()
		var kind string
		var indexes int
		if err := r.app.db.QueryRow("SELECT source_kind FROM task WHERE id=?", []byte("old")).Scan(&kind); err != nil {
			t.Fatal(err)
		}
		if err := r.app.db.QueryRow("SELECT count(*) FROM pragma_index_info('task_source_kind_id') WHERE name IN ('source_kind','id')").Scan(&indexes); err != nil {
			t.Fatal(err)
		}
		if kind != "unknown" || indexes != 2 || string(observerTestState(r, "old")) != "{}" {
			t.Fatalf("migration changed legacy state or lost its source index: %s, %d", kind, indexes)
		}
	}
}

func TestObserverProductionIsolatedFromMockReopen(t *testing.T) {
	d := fixtureEnvelope(t, "msg-dispatch-2")
	sum := sha256.Sum256([]byte("abc"))
	hash := hex.EncodeToString(sum[:])
	d.Payload["input_artifacts"] = []any{Object{"artifact_id": "seed", "hash": hash}}
	d.Payload["content_hash"] = model.DispatchHash(d.Payload)
	r := newTestServer(t, d, true, Options{})
	view := decodeTaskView(t, r.ingress(d, 200))
	id := wirejson.Str(d.Payload, "task_id")
	source := wirejson.Str(wirejson.Obj(d.Payload, "source"), "message_ref")
	var kind string
	if err := r.app.db.QueryRow("SELECT source_kind FROM task WHERE id=?", []byte(id)).Scan(&kind); err != nil || kind != "fixture" {
		t.Fatalf("new task source=%q err=%v", kind, err)
	}
	observerTestExec(r, "UPDATE task SET source_kind='unknown' WHERE id=?", []byte(id))
	r.ingress(d, 200)
	if err := r.app.db.QueryRow("SELECT source_kind FROM task WHERE id=?", []byte(id)).Scan(&kind); err != nil || kind != "unknown" {
		t.Fatalf("legacy replay source=%q err=%v", kind, err)
	}
	observerTestExec(r, "UPDATE task SET source_kind='production' WHERE id=?", []byte(id))
	// Add a fully matching, eligible production task for poll's assignment.
	var state mockservice.Task
	if err := json.Unmarshal(observerTestState(r, id), &state); err != nil {
		t.Fatal(err)
	}
	state.Eligible = true
	observerTestExec(r, "UPDATE task SET state=? WHERE id=?", wirejson.JSONBytes(state), []byte(id))
	before := observerTestState(r, id)
	manifest := message(d, "artifact_manifest", "observer-manifest", Object{
		"artifact_id": "seed", "hash": hash, "type": "text/plain", "size": 3, "local_ref": "/synthetic/path",
	})
	for _, mock := range []bool{false, true} {
		r.config.mock = mock
		r.reopen()
		r.expect(r.request("GET", "/fixture/tasks/"+id, "fixture", "", nil), 404)
		if mock {
			r.poll()
		} else {
			r.expect(r.request("GET", "/v1/poll?executor_id=pc-1&agent_id=codex-1", "executor", "", nil), 404)
		}
		r.post("/v1/events", "executor", accepted(d), 404)
		r.post("/v1/artifacts/manifest", "executor", manifest, 404)
		r.expect(r.request("GET", "/v1/artifacts/"+id+"/seed", "executor", "", nil), 404)
		r.expect(r.request("PUT", "/v1/artifacts/"+id+"/seed", "executor", "application/octet-stream", []byte("abc")), 404)
		if mock {
			r.ingress(callback(d, view, "observer-confirm", "approve"), 404)
			r.ingress(cancelMessage(d, "observer-cancel"), 404)
			r.ingress(d, 409) // Matching ID, source, content hash and target.
			observerTestExec(r, "UPDATE task SET source_ref=? WHERE id=?", []byte("other-source"), []byte(id))
			r.ingress(d, 409) // ID only.
			observerTestExec(r, "UPDATE task SET source_ref=? WHERE id=?", []byte(source), []byte(id))
			another := fixtureEnvelope(t, "msg-dispatch-2")
			another.Payload["task_id"] = "different-synthetic-task"
			another.Payload["input_artifacts"] = d.Payload["input_artifacts"]
			another.Payload["content_hash"] = model.DispatchHash(another.Payload)
			// Configure this alternate dispatch so it reaches the uniqueness check.
			configured := r.app.config.sources[source]
			configured.ContentHash = wirejson.Str(another.Payload, "content_hash")
			r.app.config.sources[source] = configured
			r.ingress(another, 409) // model.Source only.
			if err := r.app.transact(context.Background(), func(tx *sql.Tx) error {
				return mockservice.SaveTask(tx, &state)
			}); err != notFound {
				t.Fatalf("direct mock save rejected with %v", err)
			}
		} else {
			r.ingress(d, 404)
		}
		if !bytes.Equal(before, observerTestState(r, id)) {
			t.Fatal("mock paths changed production task")
		}
		var count int
		if err := r.app.db.QueryRow("SELECT count(*) FROM artifact WHERE task_id=?", []byte(id)).Scan(&count); err != nil || count != 1 {
			t.Fatalf("production artifacts changed: %d, %v", count, err)
		}
	}
}

type observerUnreadBody struct{ read bool }

func (b *observerUnreadBody) Read(buffer []byte) (int, error) { b.read = true; return 0, io.EOF }
func (b *observerUnreadBody) Close() error                    { return nil }

func TestObserverHTTPSLoginIdentityAndLimits(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := newTestServer(t, fixtureEnvelope(t, "msg-dispatch-2"), false, Options{Now: func() time.Time { return now }})
	login := func(body string) *http.Request {
		return observerTestRequest("POST", "/session", body, nil)
	}
	observerTestSend(r, login("{}"), 503)
	if err := r.app.SetObserverConfig(observerTestPolicy(false)); err != nil {
		t.Fatal(err)
	}
	badTransport := login("{}")
	unread := &observerUnreadBody{}
	badTransport.TLS, badTransport.Body = nil, unread
	badTransport.Header.Set("Forwarded", "proto=https")
	badTransport.Header.Set("X-Forwarded-Proto", "https")
	observerTestSend(r, badTransport, 403)
	if unread.read {
		t.Fatal("plaintext login read credential body")
	}
	badOrigin := login("{}")
	badOrigin.Header.Set("Origin", "https://other.example")
	observerTestSend(r, badOrigin, 403)
	missingOrigin := login("{}")
	missingOrigin.Header.Del("Origin")
	observerTestSend(r, missingOrigin, 403)
	oversize := login(strings.Repeat("x", observerMaxLoginBody+1))
	observerTestSend(r, oversize, 413)
	wrongType := login("{}")
	wrongType.Header.Set("Content-Type", "text/plain")
	observerTestSend(r, wrongType, 415)
	r.expect(r.request("GET", observerTestOrigin+"/observe/v1/tasks", "executor", "", nil), 401)
	for _, bearer := range []string{"fixture", "executor"} {
		policy := observerTestPolicy(false)
		policy.CredentialDigest = sha256.Sum256([]byte(bearer))
		if err := r.app.SetObserverConfig(policy); err == nil {
			t.Fatal("shared credential accepted")
		}
	}
	cookie := observerTestLogin(r, nil)
	if cookie.Name != observerCookie || !cookie.Secure || !cookie.HttpOnly || cookie.Path != "/" ||
		cookie.Domain != "" || cookie.SameSite != http.SameSiteStrictMode || !cookie.Expires.Equal(now.Add(observerSessionTTL)) {
		t.Fatalf("incorrect session cookie attributes for %s", cookie.Name)
	}
	get := func(cookie *http.Cookie) *http.Request { return observerTestRequest("GET", "/tasks", "", cookie) }
	insecureGet := get(cookie)
	insecureGet.TLS = nil
	insecureGet.Header.Set("X-Forwarded-Proto", "https")
	observerTestSend(r, insecureGet, 403)
	duplicate := get(cookie)
	duplicate.AddCookie(cookie)
	observerTestSend(r, duplicate, 401)
	observerTestSend(r, get(&http.Cookie{Name: observerCookie, Value: strings.Repeat("0", 64)}), 401)
	observerTestSend(r, get(nil), 401)
	business := httptest.NewRequest("GET", "/v1/poll?executor_id=pc-1&agent_id=codex-1", nil)
	business.AddCookie(cookie)
	business.Header.Set("Authorization", "Bearer executor")
	observerTestSend(r, business, 403)
	res := observerTestSend(r, get(cookie), 200)
	if !strings.Contains(res.Body.String(), `"source_status":"not_connected"`) {
		t.Fatal(res.Body.String())
	}
	replacement := observerTestLogin(r, cookie)
	observerTestSend(r, get(cookie), 401)
	for range 8 {
		observerTestSend(r, login(`{"credential":"wrong"}`), 401)
	}
	if w := observerTestSend(r, login(`{"credential":"wrong"}`), 429); w.Header().Get("Retry-After") == "" {
		t.Fatal("missing retry window")
	}
	now = now.Add(observerSessionTTL)
	observerTestSend(r, get(replacement), 401)
	observerTestLogin(r, nil)
}

type observerTestPage struct {
	Data       []observerTask `json:"data"`
	SnapshotID string         `json:"snapshot_id"`
	Next       string         `json:"next_cursor"`
}

func observerTestDecode(t *testing.T, w *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), dst); err != nil {
		t.Fatal(err)
	}
}

func TestObserverProjectionSnapshotAndHandlePriority(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var logs bytes.Buffer
	r := newTestServer(t, fixtureEnvelope(t, "msg-dispatch-2"), false, Options{
		Observer: observerTestPolicy(true), Now: func() time.Time { return now },
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
	})
	const sentinel = "PRIVATE-SYNTHETIC-SENTINEL"
	const raw = `{"view":{"dispatch":{"payload":{"instruction":"` + sentinel + `"}},"result":{"summary":"` + sentinel +
		`"},"execution_state":"running","confirmation":{"state":"pending","expires_at":1,"binding_hash":"` + sentinel +
		`"},"reply":{"state":"none","reply_ref":"` + sentinel +
		`"},"last_event_seq":3},"events":[{"type":"result","message_id":"` + sentinel +
		`","payload":{"event_seq":3,"execution_state":"succeeded","local_ref":"` + sentinel +
		`"}},{"type":"sync","payload":{"event_seq":2}},{"type":"status","payload":{"event_seq":1,"execution_state":"accepted"}}]}`
	for _, id := range []string{"é", "z", "A"} {
		observerTestRow(r, id, "production", raw)
	}
	observerTestRow(r, "hidden-fixture", "fixture", "{}")
	observerTestRow(r, "hidden-unknown", "unknown", "{}")
	observerTestExec(r, "INSERT INTO feishu_nonce(app_id,nonce,expires_at) VALUES('synthetic','nonce',1)")
	owner := observerTestLogin(r, nil)
	other := observerTestLogin(r, nil)
	get := func(path string, cookie *http.Cookie, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := observerTestSend(r, observerTestRequest("GET", path, "", cookie), status)
		if strings.Contains(w.Body.String(), sentinel) || strings.Contains(logs.String(), sentinel) {
			t.Fatal("private payload escaped the Observer projection")
		}
		for _, values := range w.Header() {
			if strings.Contains(strings.Join(values, " "), sentinel) {
				t.Fatal("private payload reached response headers")
			}
		}
		if code := map[int]string{400: "invalid_cursor", 401: "unauthorized", 403: "forbidden", 404: "not_found", 410: "cursor_expired"}[status]; code != "" {
			observerTestHandleError(t, w, code)
		}
		return w
	}
	taskPath := func(id string) string { return "/tasks/" + observerTaskID([]byte(id)) }
	var first, second, third observerTestPage
	observerTestDecode(t, get("/tasks?limit=1", owner, 200), &first)
	if len(first.Data) != 1 || first.Data[0].TaskID != observerTaskID([]byte("A")) ||
		first.Data[0].TaskHash == nil || *first.Data[0].TaskHash != *observerCorrelation("A") ||
		first.Next == "" || first.SnapshotID == "" {
		t.Fatalf("wrong first page: %+v", first)
	}
	eventsPath := taskPath("z") + "/events?limit=1"
	var events struct {
		Data      []observerEvent  `json:"data"`
		Watermark int64            `json:"watermark"`
		Coverage  observerCoverage `json:"coverage"`
		Next      string           `json:"next_cursor"`
	}
	observerTestDecode(t, get(eventsPath, owner, 200), &events)
	if len(events.Data) != 1 || events.Data[0].Seq != 1 || events.Watermark != 3 || !events.Coverage.Missing || events.Next == "" {
		t.Fatalf("wrong event projection: %+v", events)
	}
	var detail observerTask
	var detailPage struct {
		Data       observerTask `json:"data"`
		SnapshotAt *time.Time   `json:"snapshot_at"`
	}
	observerTestDecode(t, get(taskPath("z"), owner, 200), &detailPage)
	detail = detailPage.Data
	if detail.Confirmation == nil || *detail.Confirmation != "pending" || detailPage.SnapshotAt != nil {
		t.Fatal("Observer changed persisted confirmation or current detail time")
	}
	get(taskPath("hidden-fixture"), owner, 404)
	get(taskPath("hidden-unknown")+"/events", owner, 404)
	var nonces int
	if err := r.app.db.QueryRow("SELECT count(*) FROM feishu_nonce WHERE nonce='nonce' AND expires_at=1").Scan(&nonces); err != nil ||
		nonces != 1 || string(observerTestState(r, "z")) != raw {
		t.Fatalf("Observer reads changed business state: nonces=%d err=%v", nonces, err)
	}
	observerTestRow(r, "B", "production", raw)
	observerTestExec(r, "UPDATE task SET state=? WHERE id=?", []byte(`{"view":{"execution_state":"failed"}}`), []byte("z"))
	next := "/tasks?limit=1&cursor=" + first.Next
	historical := taskPath("z") + "?snapshot_id=" + first.SnapshotID
	observerTestDecode(t, get(next, owner, 200), &second)
	observerTestDecode(t, get("/tasks?limit=1&cursor="+second.Next, owner, 200), &third)
	if len(second.Data) != 1 || second.Data[0].TaskID != observerTaskID([]byte("z")) ||
		second.Data[0].Execution == nil || *second.Data[0].Execution != "running" || len(third.Data) != 1 ||
		third.Data[0].TaskID != observerTaskID([]byte("é")) || third.Next != "" {
		t.Fatal("snapshot membership, values or byte ordering changed")
	}
	observerTestDecode(t, get(historical, owner, 200), &detailPage)
	if detailPage.SnapshotAt == nil || detailPage.Data.Execution == nil || *detailPage.Data.Execution != "running" {
		t.Fatal("historical detail did not use the list projection")
	}
	var eventPage struct {
		Data      []observerEvent `json:"data"`
		Watermark int64           `json:"watermark"`
	}
	observerTestDecode(t, get(eventsPath+"&cursor="+events.Next, owner, 200), &eventPage)
	if len(eventPage.Data) != 1 || eventPage.Data[0].Seq != 3 || eventPage.Watermark != 3 {
		t.Fatal("event continuation changed after the database update")
	}
	get(taskPath("B")+"?snapshot_id="+first.SnapshotID, owner, 404)
	for _, elapsed := range []bool{false, true} {
		if elapsed {
			now = now.Add(observerSnapshotTTL)
		}
		get(next, other, 403)
		get(next+"&execution_state=running", other, 403)
		get(historical, other, 403)
		get(taskPath("B")+"?snapshot_id="+first.SnapshotID, other, 403)
		get(eventsPath+"&cursor="+events.Next, other, 403)
		get(next+"&execution_state=running", owner, 400)
		get("/tasks?limit=2&cursor="+first.Next, owner, 400)
		get("/tasks?limit=1&cursor="+first.SnapshotID, owner, 400)
		get(eventsPath+"&cursor="+first.Next, owner, 400)
		get(taskPath("A")+"/events?limit=1&cursor="+events.Next, owner, 400)
		get(taskPath("B")+"?snapshot_id="+first.SnapshotID, owner, 404)
	}
	get(next, owner, 410)
	get(historical, owner, 410)
	get(eventsPath+"&cursor="+events.Next, owner, 410)
	get("/tasks?cursor="+strings.Repeat("0", 64), owner, 400)
	now = now.Add(observerSnapshotTTL)
	get(next, owner, 400) // The ownership metadata has aged out.
	var fresh observerTestPage
	observerTestDecode(t, get("/tasks?limit=1", owner, 200), &fresh)
	freshNext := "/tasks?limit=1&cursor=" + fresh.Next
	if err := r.app.SetObserverConfig(observerTestPolicy(false)); err != nil {
		t.Fatal(err)
	}
	get(freshNext, owner, 401)
	get(freshNext, observerTestLogin(r, nil), 400)
	if err := r.app.SetObserverConfig(observerTestPolicy(true)); err != nil {
		t.Fatal(err)
	}
	owner = observerTestLogin(r, nil)
	observerTestDecode(t, get("/tasks?limit=1", owner, 200), &fresh)
	freshNext = "/tasks?limit=1&cursor=" + fresh.Next
	r.reopen()
	get(freshNext, owner, 401)
	get(freshNext, observerTestLogin(r, nil), 400)
	get("/tasks", observerTestLogin(r, nil), 200)
}

func observerTestHandleError(t *testing.T, w *httptest.ResponseRecorder, code string) {
	t.Helper()
	var body map[string]json.RawMessage
	observerTestDecode(t, w, &body)
	if string(body["code"]) != `"`+code+`"` || body["data"] != nil {
		t.Fatalf("expected %s without data, got %s", code, w.Body.String())
	}
}

func TestObserverRetiredHandleEvictionAndUnregisteredSignature(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := newTestServer(t, fixtureEnvelope(t, "msg-dispatch-2"), false, Options{
		Observer: observerTestPolicy(true), Now: func() time.Time { return now },
	})
	owner := observerTestLogin(r, nil)
	observerTestRow(r, "a", "production", "{}")
	get := func(path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return observerTestSend(r, observerTestRequest("GET", path, "", owner), status)
	}
	var first observerTestPage
	observerTestDecode(t, get("/tasks", 200), &first)
	detail := "/tasks/" + observerTaskID([]byte("a")) + "?snapshot_id="
	unissued := r.app.observer.handle("snapshot")
	observerTestHandleError(t, get(detail+unissued, 400), "invalid_cursor")
	now = now.Add(time.Second)
	var cookie *http.Cookie
	for i := range observerMaxSnapshots - 1 {
		if i%observerSessionSnapshots == 0 {
			cookie = observerTestLogin(r, nil)
		}
		observerTestSend(r, observerTestRequest("GET", "/tasks", "", cookie), 200)
	}
	// Free one active slot by retiring the first record, then retire a newer
	// snapshot early via session invalidation, all within the retention window.
	now = now.Add(observerSnapshotTTL - time.Second)
	observerTestHandleError(t, get(detail+first.SnapshotID, 410), "cursor_expired")
	peer := observerTestLogin(r, nil)
	observerTestSend(r, observerTestRequest("GET", "/tasks", "", peer), 200)
	now = now.Add(time.Second)
	observerTestHandleError(t, get(detail+first.SnapshotID, 410), "cursor_expired")
	delete(r.app.observer.sessions, peer.Value)
	observerTestHandleError(t, get(detail+first.SnapshotID, 400), "invalid_cursor")
}

func TestObserverQuotasAndFailedPublication(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := newTestServer(t, fixtureEnvelope(t, "msg-dispatch-2"), false, Options{
		Observer: observerTestPolicy(true), Now: func() time.Time { return now },
	})
	o := &r.app.observer
	owner := observerTestLogin(r, nil)
	get := func(cookie *http.Cookie, path string, code int) *httptest.ResponseRecorder {
		t.Helper()
		return observerTestSend(r, observerTestRequest("GET", path, "", cookie), code)
	}
	for range observerSessionSnapshots {
		get(owner, "/tasks", 200)
	}
	get(owner, "/tasks", 503)
	for range (observerMaxSnapshots - observerSessionSnapshots) / observerSessionSnapshots {
		cookie := observerTestLogin(r, nil)
		for range observerSessionSnapshots {
			get(cookie, "/tasks", 200)
		}
	}
	get(observerTestLogin(r, nil), "/tasks", 503)
	now = now.Add(observerSnapshotTTL)
	observerTestRow(r, "corrupt", "production", "{")
	get(owner, "/tasks", 503)
	if o.pendingTotal != 0 || len(o.pending) != 0 || len(o.snapshots) != 0 || o.bytes != 0 {
		t.Fatal("failed projection leaked a reservation or projection")
	}
	observerTestExec(r, "DELETE FROM task WHERE id=?", []byte("corrupt"))
	for i := range observerSessionCursors + 2 {
		observerTestRow(r, string(rune('a'+i)), "production", "{}")
	}
	var page observerTestPage
	path := "/tasks?limit=1"
	observerTestDecode(t, get(owner, path, 200), &page)
	first := path + "&cursor=" + page.Next
	for range observerSessionCursors - 1 {
		observerTestDecode(t, get(owner, path+"&cursor="+page.Next, 200), &page)
	}
	get(owner, path+"&cursor="+page.Next, 503)
	get(owner, first, 200) // Retrying an already issued continuation uses no slot.
	get(owner, path, 503)  // First-page publication fails at the handle limit.
	if o.pendingTotal != 0 || len(o.pending) != 0 || len(o.snapshots) != 1 || len(o.cursors) != observerSessionCursors {
		t.Fatal("failed page leaked capacity")
	}
	peer := observerTestLogin(r, nil)
	get(peer, path, 200)
	// Fill only the global cursor accounting to isolate that guard.
	for len(o.cursors) < observerMaxCursors {
		key := o.handle("cursor")
		o.cursors[key] = observerCursor{}
	}
	get(observerTestLogin(r, nil), path, 503)
	if o.pendingTotal != 0 || len(o.snapshots) != 2 || len(o.cursors) != observerMaxCursors {
		t.Fatal("global cursor rejection changed retained capacity")
	}
	unissued := o.handle("snapshot")
	get(owner, "/tasks/"+observerTaskID([]byte("a"))+"?snapshot_id="+unissued, 400)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request := observerTestRequest("GET", "/tasks", "", peer).WithContext(ctx)
	observerTestSend(r, request, 503)
	if o.pendingTotal != 0 || len(o.pending) != 0 || len(o.snapshots) != 2 {
		t.Fatal("cancelled read leaked capacity")
	}

	if err := r.app.db.Close(); err != nil {
		t.Fatal(err)
	}
	get(peer, "/tasks", 503)
	if o.pendingTotal != 0 || len(o.pending) != 0 || len(o.snapshots) != 2 {
		t.Fatal("storage failure leaked capacity")
	}
}

type observerBlockingWriter struct {
	*httptest.ResponseRecorder
	entered, release chan struct{}
}

func (w *observerBlockingWriter) WriteHeader(status int) {
	close(w.entered)
	<-w.release
	w.ResponseRecorder.WriteHeader(status)
}

func TestObserverSlowResponseReleasesPolicyLock(t *testing.T) {
	r := newTestServer(t, fixtureEnvelope(t, "msg-dispatch-2"), false, Options{Observer: observerTestPolicy(false)})
	cookie := observerTestLogin(r, nil)
	for _, req := range []*http.Request{
		observerTestRequest("GET", "/tasks", "", cookie),
		observerTestRequest("POST", "/session", `{"credential":"`+observerTestCredential+`"}`, nil),
	} {
		w := &observerBlockingWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.app.ServeHTTP(w, req)
		}()
		select {
		case <-w.entered:
		case <-time.After(2 * time.Second):
			close(w.release)
			<-done
			t.Fatal("response did not reach writer")
		}
		rotated := make(chan error, 1)
		go func() {
			policy := observerTestPolicy(false)
			policy.Origin = "https://rotated.example"
			rotated <- r.app.SetObserverConfig(policy)
		}()
		select {
		case err := <-rotated:
			close(w.release)
			<-done
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			close(w.release)
			<-done
			<-rotated
			t.Fatal("blocked writer retained the policy lock")
		}
		r.expect(w.ResponseRecorder, 200)
		if err := r.app.SetObserverConfig(observerTestPolicy(false)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestObserverRotationWhileSnapshotReserved(t *testing.T) {
	r := newTestServer(t, fixtureEnvelope(t, "msg-dispatch-2"), false, Options{Observer: observerTestPolicy(true)})
	cookie := observerTestLogin(r, nil)
	conn, err := r.app.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	o := &r.app.observer
	request := observerTestRequest("GET", "/tasks", "", cookie)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.app.ServeHTTP(w, request)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		o.mu.Lock()
		reserved := o.pendingTotal == 1
		o.mu.Unlock()
		if reserved {
			break
		}
		if time.Now().After(deadline) {
			conn.Close()
			<-done
			t.Fatal("request did not reserve capacity before waiting for SQLite")
		}
		time.Sleep(time.Millisecond)
	}
	// Changing away and back still invalidates the in-flight generation.
	away := observerTestPolicy(false)
	if err := r.app.SetObserverConfig(away); err != nil {
		conn.Close()
		<-done
		t.Fatal(err)
	}
	if err := r.app.SetObserverConfig(observerTestPolicy(true)); err != nil {
		conn.Close()
		<-done
		t.Fatal(err)
	}
	conn.Close()
	<-done
	r.expect(w, 401)
	if o.pendingTotal != 0 || len(o.pending) != 0 || len(o.snapshots) != 0 {
		t.Fatal("rotated request retained resources")
	}
}
