package handler

import (
	"database/sql"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service"
)

const collabURL = "/v1/collab"

type collabL1 struct {
	*testServer
	now                                        *time.Time
	scope                                      Object
	space, worker, router, workerID, wakeClaim string
}

func newCollabL1(t *testing.T) *collabL1 {
	t.Helper()
	now := time.UnixMilli(1780000000000)
	r := newTestServer(t, fixtureEnvelope(t, "msg-dispatch-2"), false, Options{Now: func() time.Time { return now }})
	scope := Object{"directories": []any{"/workspace/project"}, "actions": []any{"edit"}}
	r.config.collab = map[string]Object{}
	for _, d := range []string{"daemon-a", "daemon-b"} {
		r.config.collab[service.Digest([]byte(d))] = Object{"role": "daemon", "subject": d, "daemon_id": d, "owner_id": "owner", "scope": scope}
	}
	r.config.collab[service.Digest([]byte("daemon-peer"))] = Object{"role": "daemon", "subject": "daemon-peer", "daemon_id": "daemon-a", "owner_id": "owner", "scope": scope}
	r.config.collab[service.Digest([]byte("user-a"))] = Object{"role": "user", "subject": "owner"}
	r.config.collab[service.Digest([]byte("user-b"))] = Object{"role": "user", "subject": "other"}
	r.reopen()
	return &collabL1{testServer: r, now: &now, scope: scope}
}

func (l *collabL1) call(method, path, bearer string, b Object, status int) Object {
	l.t.Helper()
	w := l.request(method, collabURL+path, bearer, "application/json", wirejson.JSONBytes(b))
	l.expect(w, status)
	o, err := dal.CollabObject(w.Body.Bytes())
	if err != nil {
		l.t.Fatal(err)
	}
	if status == 403 && !wirejson.Same(o, Object{"code": "unauthorized", "message": "request is outside the verified scope"}) {
		l.t.Fatal(o)
	}
	return o
}

func (l *collabL1) write(path, bearer, req string, b Object, status int) Object {
	l.t.Helper()
	b["request_id"] = req
	return l.call("POST", path, bearer, b, status)
}

func (l *collabL1) caps() {
	l.t.Helper()
	l.write("/daemons/daemon-a/capabilities", "daemon-a", "caps", Object{"capabilities": Object{
		"tools": []string{"codex"}, "bind_existing": true, "input_busy": true, "exclusive_turn": true,
		"resume": true, "orphan_reconcile": true, "visible_spawn": false, "background_spawn": true, "ws_wakeup": true,
	}}, 200)
}

func TestWakeupCapabilityReplayPreservesCurrentDeclaration(t *testing.T) {
	l := newCollabL1(t)
	l.config.wakeup = true
	l.reopen()
	write := func(requestID string, enabled bool) {
		t.Helper()
		out := l.write("/daemons/daemon-a/capabilities", "daemon-a", requestID, Object{"capabilities": Object{
			"tools": []string{"codex"}, "ws_wakeup": enabled,
		}}, 200)
		if out["ws_wakeup"] != enabled || out["http_fallback"] != true {
			t.Fatalf("capabilities response for %s: %v", requestID, out)
		}
	}

	write("caps-a", true)
	write("caps-b", false)
	disabled := l.app.collabHub.declarations["daemon-a"]
	if disabled.enabled || disabled.order == 0 {
		t.Fatalf("expected a disabled declaration, got %+v", disabled)
	}
	order := l.app.collabHub.order.Load()

	write("caps-a", true)
	if got := l.app.collabHub.declarations["daemon-a"]; got != disabled || l.app.collabHub.order.Load() != order {
		t.Fatalf("replay changed Hub declaration or order: got %+v / %d, want %+v / %d",
			got, l.app.collabHub.order.Load(), disabled, order)
	}
	if err := l.app.transact(t.Context(), func(tx *sql.Tx) error {
		snapshot, err := dal.CollabGet(tx, dal.Daemons, "daemon-a")
		if err == nil && snapshot["ws_wakeup"] != false {
			t.Errorf("replay changed persisted capability: %v", snapshot)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	write("caps-c", true)
	if got := l.app.collabHub.declarations["daemon-a"]; !got.enabled || got.order <= disabled.order {
		t.Fatalf("fresh capability did not reopen Hub: %+v", got)
	}
}

func (l *collabL1) setup() {
	l.t.Helper()
	l.setupSpace("")
}

func (l *collabL1) setupSpace(suffix string) {
	l.t.Helper()
	l.caps()
	write := func(path, bearer, request string, body Object, status int) Object {
		l.t.Helper()
		return l.write(path, bearer, request+suffix, body, status)
	}
	create := Object{"role": "worker", "session_id": "terminal" + suffix, "create_request": "create" + suffix, "cwd": "/workspace/project", "scope": l.scope}
	token := wirejson.Str(write("/tokens", "daemon-a", "issue-create", create, 200), "token")
	if got := wirejson.Str(write("/tokens", "daemon-a", "issue-create", create, 200), "token"); got != token {
		l.t.Fatal("issuance replay differs")
	}
	body := Object{"name": "name", "scope": l.scope}
	space := write("/spaces", token, "create", body, 201)
	if wirejson.Str(space, "state") != "awaiting_attach" || !wirejson.Same(space, write("/spaces", token, "create", body, 201)) {
		l.t.Fatal(space)
	}
	write("/spaces", token, "create", Object{"name": "changed", "scope": l.scope}, 409)
	l.space = "/spaces/" + wirejson.Str(space, "space_id")
	worker := Object{"role": "worker", "space_id": space["space_id"], "session_id": "terminal" + suffix, "cwd": "/workspace/project", "attach_proof_hash": service.Digest([]byte("proof"))}
	l.worker = wirejson.Str(write("/tokens", "daemon-a", "issue-worker", worker, 200), "token")
	attach := Object{"tool": "codex", "session_id": "terminal" + suffix, "cwd": "/workspace/project", "attach_proof": "proof", "capabilities": Object{"bind_existing": true, "input_busy": true}}
	write(l.space+"/wake", l.worker, "early", Object{}, 409)
	write(l.space+"/attachments", l.worker, "missing-cap", attach, 409)
	wirejson.Obj(attach, "capabilities")["exclusive_turn"] = true
	attached := write(l.space+"/attachments", l.worker, "attach", attach, 201)
	if !wirejson.Same(attached, write(l.space+"/attachments", l.worker, "attach", attach, 201)) || l.state() != "ready" {
		l.t.Fatal(attached)
	}
	l.workerID = wirejson.Str(attached, "worker_id")
	wake := write(l.space+"/wake", l.worker, "wake", Object{}, 202)
	workID := wirejson.Str(wake, "work_id")
	work := l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200)
	if len(wirejson.List(work, "items")) != 1 || l.state() != "ready" {
		l.t.Fatal(work)
	}
	l.wakeClaim = wirejson.Str(write("/claims", "daemon-a", "wake-claim", Object{"daemon_id": "daemon-a", "work_id": workID}, 200), "claim_id")
	if l.state() != "running" {
		l.t.Fatal(l.state())
	}
	write("/claims/"+l.wakeClaim+"/events", "daemon-a", "router-started", Object{"seq": 1, "kind": "started", "evidence": Object{"session_id": "router-session" + suffix}}, 200)
	l.router = wirejson.Str(write("/tokens", "daemon-a", "issue-router", Object{"role": "router", "space_id": space["space_id"], "claim_id": l.wakeClaim}, 200), "token")
}

func (l *collabL1) resignWorker(request string) string {
	l.t.Helper()
	return wirejson.Str(l.write("/tokens", "daemon-a", request, Object{
		"role": "worker", "space_id": strings.TrimPrefix(l.space, "/spaces/"), "session_id": "terminal",
		"cwd": "/workspace/project", "attach_proof_hash": service.Digest([]byte("proof")),
	}, 200), "token")
}

func (l *collabL1) rewake(request string) string {
	l.t.Helper()
	wake := l.write(l.space+"/wake", l.worker, request, Object{}, 202)
	claim := l.write("/claims", "daemon-a", request+"-claim", Object{"daemon_id": "daemon-a", "work_id": wake["work_id"]}, 200)
	return wirejson.Str(l.write("/tokens", "daemon-a", request+"-token", Object{"role": "router", "space_id": l.space[len("/spaces/"):], "claim_id": claim["claim_id"]}, 200), "token")
}

func (l *collabL1) state() string {
	l.t.Helper()
	return wirejson.Str(wirejson.Obj(l.call("GET", l.space, "user-a", nil, 200), "space"), "state")
}

func (l *collabL1) task() (Object, Object) {
	l.t.Helper()
	body := Object{"worker_id": l.workerID, "instruction": "do work", "scope": l.scope}
	task := l.write(l.space+"/tasks", l.router, "task", body, 202)
	if !wirejson.Same(task, l.write(l.space+"/tasks", l.router, "task", body, 202)) {
		l.t.Fatal("dispatch replay differs")
	}
	l.write(l.space+"/tasks", l.router, "task", Object{"worker_id": l.workerID, "instruction": "changed", "scope": l.scope}, 409)
	work := l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200)
	for _, raw := range wirejson.List(work, "items") {
		item := raw.(Object)
		if wirejson.Str(item, "kind") == "task" {
			return task, item
		}
	}
	l.t.Fatalf("missing task work: %v", work)
	return nil, nil
}

func TestCollabL1HTTP(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	out := l.call("GET", "/wake", l.worker, nil, 409)
	if !wirejson.Same(out, Object{"code": "not_ready", "message": model.NotReady.Message, "ws_wakeup": false, "http_fallback": true}) {
		t.Fatal(out)
	}
	l.write(l.space+"/decisions", l.router, "decision", Object{"question": "continue?"}, 202)
	if l.state() != "waiting_user" {
		t.Fatal(l.state())
	}
	l.write("/claims/"+l.wakeClaim+"/events", "daemon-a", "resume-idle", Object{"seq": 2, "kind": "resumed", "evidence": Object{"session_id": "router-session", "verified": true}}, 200)
	if l.state() != "ready" {
		t.Fatal(l.state())
	}
	task, item := l.task()
	dispatchedAt := l.now.UnixMilli()
	taskID := wirejson.Str(task, "task_id")
	path := l.space + "/tasks/" + taskID
	l.write(l.space+"/finish", l.router, "early-finish", Object{"summary": "done"}, 409)
	l.call("GET", l.space+"/workers", l.router, nil, 200)
	l.write(l.space+"/questions", l.worker, "question", Object{"text": "what next?"}, 202)
	l.call("GET", l.space+"/log", l.router, nil, 200)
	l.write(path+"/steer", l.router, "steer", Object{"instruction": "clarify"}, 202)
	work := wirejson.Str(item, "work_id")
	// The daemon can detect occupancy, but the specific claim must be idle.
	l.write("/claims", "daemon-a", "busy-worker", Object{
		"daemon_id": "daemon-a", "work_id": work, "session_id": "terminal", "input_busy": true, "exclusive_turn": true,
	}, 409)
	b := Object{"daemon_id": "daemon-a", "work_id": work, "session_id": "terminal", "input_busy": false, "exclusive_turn": true}
	l.write("/claims", "daemon-b", "foreign-before", Object{"daemon_id": "daemon-b", "work_id": work}, 403)
	var group sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, 2)
	// The same controller's retries get the stored claim, independent of HTTP connection.
	for i := range 2 {
		group.Go(func() {
			body := Object{"request_id": fmt.Sprintf("competing-%d", i)}
			for k, v := range b {
				body[k] = v
			}
			responses <- l.request("POST", collabURL+"/claims", "daemon-a", "application/json", wirejson.JSONBytes(body))
		})
	}
	group.Wait()
	r1, r2 := <-responses, <-responses
	l.expect(r1, 200)
	l.expect(r2, 200)
	cl, err := dal.CollabObject(r1.Body.Bytes())
	if err != nil || r1.Body.String() != r2.Body.String() {
		t.Fatal("multiple claim IDs", err)
	}
	first := wirejson.Str(cl, "claim_id")
	l.write("/claims", "daemon-peer", "competing-controller", b, 409)
	l.write("/claims", "daemon-b", "foreign-after", Object{"daemon_id": "daemon-b", "work_id": work}, 403)
	evidence := Object{"task_id": taskID, "session_id": "terminal", "claim_id": first, "turn_id": "turn"}
	*l.now = l.now.Add(time.Second)
	startedAt := l.now.UnixMilli()
	l.write("/claims/"+first+"/events", "daemon-a", "start", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
	binding := Object{"role": "worker", "space_id": l.space[len("/spaces/"):], "session_id": "terminal", "cwd": "/workspace/project",
		"attach_proof_hash": service.Digest([]byte("proof")), "task_id": taskID, "claim_id": first}
	token := wirejson.Str(l.write("/tokens", "daemon-a", "issue-task", binding, 200), "token")
	l.write(l.space+"/tasks/other/reports", token, "cross-task", Object{"seq": 1, "kind": "progress"}, 403)
	l.write(path+"/reports", l.worker, "unscoped", Object{"seq": 1, "kind": "progress"}, 403)
	l.write(path+"/reports", token, "gap", Object{"seq": 2, "kind": "progress"}, 409)
	l.write(path+"/reports", token, "block", Object{"seq": 1, "kind": "blocked"}, 200)
	if l.state() != "waiting_user" {
		t.Fatal(l.state())
	}
	l.write("/claims/"+l.wakeClaim+"/events", "daemon-a", "resume", Object{"seq": 3, "kind": "resumed", "evidence": Object{"session_id": "router-session", "verified": true}}, 200)
	if l.state() != "running" {
		t.Fatal(l.state())
	}
	l.write(path+"/cancel", l.router, "cancel", Object{"reason": "stop"}, 202)
	l.write("/claims/"+first+"/events", "daemon-a", "ack", Object{"seq": 2, "kind": "cancel_ack", "evidence": evidence}, 200)
	l.write(l.space+"/finish", l.router, "still-pending", Object{"summary": "done"}, 409)
	blob := []byte("artifact")
	l.write(path+"/artifacts", token, "artifact", Object{"artifact_id": "file", "hash": service.Digest(blob), "size": len(blob), "type": "text/plain"}, 201)
	l.expect(l.request("PUT", collabURL+path+"/artifacts/file", token, "application/octet-stream", blob), 204)
	l.call("GET", l.space+"/artifacts", l.router, nil, 200)
	l.reopen()
	l.worker = l.resignWorker("resign-worker-" + l.app.serverEpoch)
	if l.state() != "unknown" {
		t.Fatal(l.state())
	}
	evidence["state"] = "cancelled"
	result := Object{"seq": 2, "kind": "result", "evidence": evidence, "artifact_ids": []string{"file"}}
	l.write(path+"/reports", token, "old-epoch-result", result, 403)
	token = wirejson.Str(l.write("/tokens", "daemon-a", "issue-task-after-restart", binding, 200), "token")
	*l.now = l.now.Add(time.Second)
	resultAt := l.now.UnixMilli()
	l.write(path+"/reports", token, "result", result, 200)
	l.write(path+"/reports", token, "replayed-result", result, 200)
	*l.now = l.now.Add(time.Second)
	l.write("/claims/"+first+"/events", "daemon-a", "stop", Object{"seq": 3, "kind": "stopped", "evidence": evidence}, 200)
	timing := wirejson.Obj(l.call("GET", "/workbench"+path, "user-a", nil, 200), "task")
	if wirejson.Num(timing, "created_at") != dispatchedAt || wirejson.Num(timing, "started_at") != startedAt ||
		wirejson.Num(timing, "result_at") != resultAt || wirejson.Num(timing, "finished_at") != l.now.UnixMilli() {
		t.Fatal(timing)
	}
	l.write("/claims/"+l.wakeClaim+"/events", "daemon-a", "reconcile", Object{"seq": 4, "kind": "reconcile", "evidence": Object{"session_id": "router-session", "verified": true}}, 200)
	if l.state() != "ready" {
		t.Fatal(l.state())
	}
	l.router = l.rewake("finish-wake")
	l.write(l.space+"/workers/"+l.workerID+"/detach", l.worker, "detach", Object{}, 202)
	if l.state() != "awaiting_attach" {
		t.Fatal(l.state())
	}
	l.write(l.space+"/finish", l.router, "finish", Object{"summary": "done"}, 200)
	if l.state() != "finished" {
		t.Fatal(l.state())
	}
}

func TestCollabL1Permissions(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	for _, route := range collabRoutes {
		if route.Path == "" {
			continue
		}
		path := "/" + route.Path
		for _, pair := range []struct{ old, new string }{{"spaces/:space", l.space[1:]}, {":worker", l.workerID}, {":task", "task"}, {":claim", "claim"}, {":artifact", "file"}, {":spawn", "spawn"}, {":daemon", "daemon-a"}, {":item", "item"}} {
			path = strings.ReplaceAll(path, pair.old, pair.new)
		}
		for _, role := range []struct{ role, token string }{{"user", "user-a"}, {"worker", l.worker}, {"router", l.router}, {"daemon", "daemon-a"}, {"", ""}, {"", "forged"}} {
			if !slices.Contains(strings.Fields(route.Roles), role.role) {
				l.call(route.Method, path, role.token, Object{"request_id": "forbidden", "role": "router"}, 403)
			}
		}
	}
	l.call("GET", "/spaces/other", l.worker, nil, 403)
	l.call("GET", "/daemons/daemon-b/work", "daemon-a", nil, 403)
	l.write(l.space+"/spawns", l.router, "reserved", Object{"tool": "claude_code"}, 409)
	var count int
	if err := l.app.db.QueryRow("SELECT count(*) FROM collab_request WHERE request_id='forbidden'").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestCollabL1OldDatabase(t *testing.T) {
	d := fixtureEnvelope(t, "msg-dispatch-2")
	d.Payload["input_artifacts"] = []any{Object{"artifact_id": "seed", "hash": service.Digest([]byte("abc"))}}
	d.Payload["content_hash"] = model.DispatchHash(d.Payload)
	l := newTestServer(t, d, false, Options{})
	l.ingress(d, 200)
	for _, q := range []string{"DROP TABLE collab_request", "DROP TABLE collab_event", "DROP TABLE collab_space", "DROP TABLE collab_worker", "DROP TABLE collab_task", "DROP TABLE collab_claim", "DROP TABLE collab_spawn", "DROP TABLE collab_token", "DROP TABLE collab_daemon", "DROP TABLE collab_artifact"} {
		if _, err := l.app.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	l.reopen()
	l.expect(l.request("GET", "/fixture/tasks/"+wirejson.Str(d.Payload, "task_id"), "fixture", "", nil), 200)
	l.poll("dispatch")
	l.post("/v1/events", "executor", accepted(d), 200)
	l.expect(l.request("GET", "/v1/artifacts/"+wirejson.Str(d.Payload, "task_id")+"/seed", "executor", "", nil), 200)
	contents := []byte("verified output")
	l.post("/v1/artifacts/manifest", "executor", message(d, "artifact_manifest", "output", Object{
		"artifact_id": "output", "size": len(contents), "hash": service.Digest(contents), "type": "text/plain", "local_ref": "output.txt",
	}), 204)
	output := "/v1/artifacts/" + wirejson.Str(d.Payload, "task_id") + "/output"
	l.expect(l.request("PUT", output, "executor", "application/octet-stream", contents), 204)
	l.expect(l.request("GET", output, "executor", "", nil), 200)
	l.expect(l.request("GET", "/v1/poll?executor_id=pc-1&agent_id=codex-1", "daemon-a", "", nil), 401)
	l.expect(l.request("GET", "/v1/poll?executor_id=pc-1&agent_id=codex-1", "outsider", "", nil), 403)
	l.ingress(d, 200)
	var found string
	if err := l.app.db.QueryRow("SELECT name FROM sqlite_master WHERE name='collab_space'").Scan(&found); err == sql.ErrNoRows || err != nil {
		t.Fatal(err)
	}
}

func TestCollabL1CompetingControllers(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	task, item := l.task()
	var group sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, 2)
	for _, controller := range []string{"daemon-a", "daemon-peer"} {
		group.Go(func() {
			body := Object{"request_id": "race", "daemon_id": "daemon-a", "work_id": item["work_id"],
				"session_id": "terminal", "input_busy": false, "exclusive_turn": true}
			responses <- l.request("POST", collabURL+"/claims", controller, "application/json", wirejson.JSONBytes(body))
		})
	}
	group.Wait()
	close(responses)
	result := map[int]int{}
	for response := range responses {
		result[response.Code]++
	}
	if result[200] != 1 || result[409] != 1 {
		t.Fatal(result)
	}
	var n int
	if err := l.app.db.QueryRow(`SELECT count(*) FROM collab_claim WHERE json_extract(data,'$.task_id')=?`, task["task_id"]).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestCollabL1DetachAndQueuedCancellation(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	task, item := l.task()
	path := l.space + "/tasks/" + wirejson.Str(task, "task_id")
	l.write(path+"/cancel", l.router, "cancel-queued", Object{"reason": "stop queued work"}, 202)
	l.write(l.space+"/workers/"+l.workerID+"/detach", l.worker, "detach", Object{}, 202)
	view := l.call("GET", l.space, l.worker, nil, 200)
	if l.state() != "awaiting_attach" || wirejson.Str(wirejson.List(view, "tasks")[0].(Object), "state") != "accepted" {
		t.Fatal(view)
	}
	l.write(l.space+"/finish", l.router, "incomplete", Object{"summary": "done"}, 409)
	l.write("/claims", "daemon-a", "launch-cancelled", Object{"daemon_id": "daemon-a", "work_id": item["work_id"]}, 409)
	l.write("/claims", "daemon-a", "revoke-queued", Object{"daemon_id": "daemon-a", "work_id": item["work_id"], "revoked_before_start": true}, 200)
	l.write(l.space+"/finish", l.router, "complete", Object{"summary": "done"}, 200)
	l.write(l.space+"/decisions", l.router, "reopen-finished", Object{"question": "continue?"}, 403)
	if l.state() != "finished" {
		t.Fatal(l.state())
	}
}

func TestCollabL1RouterStopAndExplicitRewake(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	workPath := "/daemons/daemon-a/work"
	poll := func(after int64) Object {
		return l.call("GET", fmt.Sprintf("%s?after=%d", workPath, after), "daemon-a", nil, 200)
	}
	eventPath := "/claims/" + l.wakeClaim + "/events"
	claim := func(req string, notice Object, status int) Object {
		return l.write("/claims", "daemon-a", req, Object{"daemon_id": "daemon-a", "work_id": notice["work_id"]}, status)
	}
	running := l.write(l.space+"/wake", l.worker, "wake-while-running", Object{}, 202)
	claim("claim-while-running", running, 409)
	before := wirejson.Num(poll(0), "next_cursor")
	stop := Object{"seq": 2, "kind": "stopped", "evidence": Object{"claim_id": l.wakeClaim, "session_id": "wrong", "verified": true}}
	l.write(eventPath, "daemon-a", "wrong-session", stop, 409)
	wirejson.Obj(stop, "evidence")["session_id"] = "router-session"
	wirejson.Obj(stop, "evidence")["claim_id"] = "wrong"
	l.write(eventPath, "daemon-a", "wrong-claim", stop, 409)
	wirejson.Obj(stop, "evidence")["claim_id"] = l.wakeClaim
	wirejson.Obj(stop, "evidence")["verified"] = false
	l.write(eventPath, "daemon-a", "unverified-stop", stop, 409)
	wirejson.Obj(stop, "evidence")["verified"] = true
	l.write(eventPath, "daemon-a", "stop", stop, 200)
	l.reopen()
	l.worker = l.resignWorker("resign-worker-" + l.app.serverEpoch)
	if l.state() != "ready" {
		t.Fatal(l.state())
	}
	afterStop := poll(before)
	if len(wirejson.List(afterStop, "items")) != 0 || len(wirejson.List(afterStop, "claims")) != 0 {
		t.Fatal(afterStop)
	}
	claim("claim-obsolete-notice", running, 409)
	rewake := func(req, oldID string, cursor int64) Object {
		t.Helper()
		wake := l.write(l.space+"/wake", l.worker, req, Object{}, 202)
		if wirejson.Str(wake, "work_id") == "" || wake["work_id"] == oldID || wake["session_id"] != "router-session" {
			t.Fatal(wake)
		}
		got := poll(cursor)
		items := wirejson.List(got, "items")
		if len(items) != 1 || items[0].(Object)["work_id"] != wake["work_id"] ||
			items[0].(Object)["session_id"] != "router-session" || wirejson.Num(got, "next_cursor") <= cursor {
			t.Fatal(got)
		}
		if !wirejson.Same(wake, l.write(l.space+"/wake", l.worker, req, Object{}, 202)) || !wirejson.Same(got, poll(cursor)) {
			t.Fatal("replay changed work")
		}
		return wake
	}
	wake := rewake("wake-after-stop", l.wakeClaim, before)
	if l.state() != "ready" {
		t.Fatal(l.state())
	}
	next := claim("claim-after-stop", wake, 200)
	if next["session_id"] != "router-session" || l.state() != "running" {
		t.Fatal(next)
	}
	path := "/claims/" + wirejson.Str(next, "claim_id") + "/events"
	l.write(path, "daemon-a", "wrong-resume", Object{"seq": 1, "kind": "started", "evidence": Object{"session_id": "wrong"}}, 409)
	l.write(path, "daemon-a", "resumed-start", Object{"seq": 1, "kind": "started", "evidence": Object{"session_id": "router-session"}}, 200)
	l.write(path, "daemon-a", "lost", Object{"seq": 2, "kind": "unknown"}, 200)
	cursor := wirejson.Num(poll(0), "next_cursor")
	l.write(l.space+"/wake", l.worker, "blocked-wake", Object{}, 409)
	if got := poll(cursor); len(wirejson.List(got, "items")) != 0 || wirejson.Num(got, "next_cursor") != cursor || l.state() != "unknown" {
		t.Fatal(got)
	}
	l.write(path, "daemon-a", "wrong-reconcile", Object{"seq": 3, "kind": "reconcile", "evidence": Object{"session_id": "wrong", "verified": true}}, 409)
	l.write(path, "daemon-a", "reconcile", Object{"seq": 3, "kind": "reconcile", "evidence": Object{"session_id": "router-session", "verified": true}}, 200)
	if got := poll(cursor); len(wirejson.List(got, "items")) != 0 || len(wirejson.List(got, "claims")) != 0 || l.state() != "ready" {
		t.Fatal(got)
	}
	resumed := claim("claim-after-reconcile", rewake("wake-after-reconcile", wirejson.Str(wake, "work_id"), cursor), 200)
	if resumed["session_id"] != "router-session" {
		t.Fatal(resumed)
	}
}

func TestCollabL1RouterClaimLifecycle(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	task, _ := l.task()
	taskPath := l.space + "/tasks/" + wirejson.Str(task, "task_id")
	old := l.router
	issue := Object{"role": "router", "space_id": l.space[len("/spaces/"):], "claim_id": l.wakeClaim}
	assertRevoked := func() {
		t.Helper()
		var before, after int
		if err := l.app.db.QueryRow("SELECT count(*) FROM collab_request").Scan(&before); err != nil {
			t.Fatal(err)
		}
		l.write("/tokens", "daemon-a", "issue-router", issue, 403)
		l.write("/tokens", "daemon-a", "refresh-router", issue, 403)
		l.write(l.space+"/tasks", old, "blocked-task", Object{"worker_id": l.workerID, "instruction": "blocked", "scope": l.scope}, 403)
		l.write(l.space+"/spawns", old, "blocked-spawn", Object{"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "blocked"}, 403)
		l.write(taskPath+"/steer", old, "blocked-steer", Object{"instruction": "blocked"}, 403)
		for _, suffix := range []string{"", "/workers", "/artifacts", "/log", "/spawns/unknown"} {
			l.call("GET", l.space+suffix, old, nil, 403)
		}
		if err := l.app.db.QueryRow("SELECT count(*) FROM collab_request").Scan(&after); err != nil || before != after {
			t.Fatal(before, after, err)
		}
	}
	events := "/claims/" + l.wakeClaim + "/events"
	l.write(events, "daemon-a", "router-unknown", Object{"seq": 2, "kind": "unknown"}, 200)
	assertRevoked()
	recoverIssue := Object{"role": "router", "space_id": issue["space_id"], "claim_id": issue["claim_id"], "router_recovery": true}
	l.write("/tokens", "daemon-b", "foreign-recovery", recoverIssue, 403)
	dormant := wirejson.Str(l.write("/tokens", "daemon-a", "recover-router-token", recoverIssue, 200), "token")
	l.call("GET", l.space, dormant, nil, 403)
	l.write(l.space+"/tasks", dormant, "before-recovery", Object{"worker_id": l.workerID,
		"instruction": "blocked", "scope": l.scope}, 403)
	l.write(events, "daemon-a", "router-resumed", Object{"seq": 3, "kind": "resumed", "evidence": Object{
		"session_id": "router-session", "verified": true,
	}}, 200)
	l.call("GET", l.space, dormant, nil, 200)
	l.call("GET", l.space, old, nil, 403)
	l.write("/tokens", "daemon-a", "issue-router", issue, 403)
	fresh := wirejson.Str(l.write("/tokens", "daemon-a", "resumed-mint", issue, 200), "token")
	l.call("GET", l.space, fresh, nil, 200)
	evidence := Object{"claim_id": l.wakeClaim, "session_id": "router-session", "verified": true}
	l.write(events, "daemon-a", "router-stop", Object{"seq": 4, "kind": "stopped", "evidence": evidence}, 200)
	l.call("GET", l.space, dormant, nil, 403)
	l.write("/tokens", "daemon-a", "completed-recovery", recoverIssue, 403)
	if l.state() != "ready" {
		t.Fatal(l.state())
	}
	assertRevoked()
	l.router = l.rewake("lifecycle-wake")
	assertRevoked()
	l.call("GET", l.space+"/workers", l.router, nil, 200)
	l.write(l.space+"/tasks", l.router, "new-router-task", Object{"worker_id": l.workerID, "instruction": "new generation", "scope": l.scope}, 202)
}

func TestCollabL1ClaimOwnerIsolation(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	l.app.config.collab[service.Digest([]byte("cross-owner"))] = Object{
		"role": "daemon", "daemon_id": "daemon-a", "subject": "daemon-a", "owner_id": "other", "scope": l.scope,
	}
	path := "/daemons/daemon-a/work"
	own := l.call("GET", path, "daemon-a", nil, 200)
	if len(wirejson.List(own, "claims")) != 1 {
		t.Fatal(own)
	}
	foreign := l.call("GET", path, "cross-owner", nil, 200)
	if len(wirejson.List(foreign, "claims")) != 0 || len(wirejson.List(foreign, "items")) != 0 {
		t.Fatal("foreign work disclosed")
	}
	l.write("/claims/"+l.wakeClaim+"/events", "cross-owner", "forged-event", Object{"seq": 2, "kind": "unknown"}, 403)
}

func TestCollabCompletionChannels(t *testing.T) {
	for _, order := range []string{"result-first", "stopped-first", "concurrent", "disputed"} {
		t.Run(order, func(t *testing.T) {
			l := newCollabL1(t)
			l.setup()
			dispatched, work := l.task()
			taskID := wirejson.Str(dispatched, "task_id")
			taskPath := l.space + "/tasks/" + taskID
			cl := l.write("/claims", "daemon-a", "claim-channels", Object{"daemon_id": "daemon-a", "work_id": work["work_id"],
				"session_id": "terminal", "input_busy": false, "exclusive_turn": true}, 200)
			claimID := wirejson.Str(cl, "claim_id")
			events := "/claims/" + claimID + "/events"
			binding := Object{"role": "worker", "space_id": strings.TrimPrefix(l.space, "/spaces/"), "session_id": "terminal",
				"cwd": "/workspace/project", "attach_proof_hash": service.Digest([]byte("proof")), "task_id": taskID, "claim_id": claimID}
			worker := wirejson.Str(l.write("/tokens", "daemon-a", "channels-worker", binding, 200), "token")
			evidence := Object{"task_id": taskID, "session_id": "terminal", "claim_id": claimID, "turn_id": "turn"}
			l.write(events, "daemon-a", "channels-start", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
			stopped := Object{"task_id": taskID, "session_id": "terminal", "claim_id": claimID, "turn_id": "turn", "state": "succeeded"}
			resultEvidence := stopped
			if order == "disputed" {
				resultEvidence = Object{"task_id": taskID, "session_id": "terminal", "claim_id": claimID, "turn_id": "turn", "state": "failed"}
			}
			report := Object{"seq": 1, "kind": "result", "summary": "the summary", "evidence": resultEvidence, "request_id": "channels-result"}
			stop := Object{"seq": 2, "kind": "stopped", "evidence": stopped, "request_id": "channels-stop"}
			sendReport := func() *httptest.ResponseRecorder {
				return l.request("POST", collabURL+taskPath+"/reports", worker, "application/json", wirejson.JSONBytes(report))
			}
			sendStop := func() *httptest.ResponseRecorder {
				return l.request("POST", collabURL+events, "daemon-a", "application/json", wirejson.JSONBytes(stop))
			}
			task := func() Object { return wirejson.Obj(l.call("GET", taskPath, "user-a", nil, 200), "task") }
			switch order {
			case "result-first", "disputed":
				l.expect(sendReport(), 200)
				if view := task(); view["state"] != "running" || view["result_received"] != true || view["execution_stopped"] == true {
					t.Fatalf("summary changed execution state: %v", view)
				}
				l.write(l.space+"/finish", l.router, "channels-too-early", Object{"summary": "done"}, 409)
				l.expect(sendStop(), 200)
			case "stopped-first":
				l.expect(sendStop(), 200)
				if view := task(); view["state"] != "succeeded" || view["result_received"] == true {
					t.Fatalf("missing summary was not represented: %v", view)
				}
				l.write(l.space+"/finish", l.router, "channels-finish", Object{"summary": "done"}, 200)
				worker = wirejson.Str(l.write("/tokens", "daemon-a", "channels-late-worker", binding, 200), "token")
				l.expect(sendReport(), 200)
			case "concurrent":
				replies := make(chan *httptest.ResponseRecorder, 2)
				go func() { replies <- sendReport() }()
				go func() { replies <- sendStop() }()
				l.expect(<-replies, 200)
				l.expect(<-replies, 200)
			}
			l.expect(sendReport(), 200)
			l.expect(sendStop(), 200)
			stop["request_id"], stop["seq"] = "new-stop-request", 3
			l.expect(sendStop(), 200)
			report["request_id"], report["seq"] = "new-result-request", 2
			l.expect(sendReport(), 200)
			report["request_id"], report["summary"] = "conflict-result", "contradicts original"
			l.expect(sendReport(), 409)
			view := l.call("GET", taskPath, "user-a", nil, 200)
			if wirejson.Obj(view, "task")["state"] != "succeeded" || wirejson.Obj(view, "task")["execution_stopped"] != true ||
				wirejson.Obj(view, "result")["summary"] != "the summary" || (wirejson.Obj(view, "task")["result_conflict"] == true) != (order == "disputed") {
				t.Fatal(view)
			}
		})
	}
}

func TestCollabWorkPagesBoundedAndScoped(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	path := "/daemons/daemon-a/work"
	ids := map[string]bool{}
	for i := range 13 {
		size := 100_000
		if i == 3 {
			size = 550_000
		}
		item := l.write(l.space+"/messages", "user-a", fmt.Sprint("large-message-", i),
			Object{"text": strings.Repeat("x", size)}, 202)
		ids[wirejson.Str(item, "delivery_id")] = true
	}
	read := func(path string) Object {
		t.Helper()
		w := l.request("GET", collabURL+path, "daemon-a", "application/json", nil)
		l.expect(w, 200)
		if w.Body.Len() > 256*1024 {
			t.Fatalf("page was %d bytes", w.Body.Len())
		}
		out, err := dal.CollabObject(w.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	page := read(path + "?after=0&limit=5")
	epoch := wirejson.Str(page, "server_epoch")
	var pages, large int
	for {
		pages++
		if pages > 30 || wirejson.Str(page, "server_epoch") != epoch {
			t.Fatal("invalid scan progression")
		}
		for _, row := range wirejson.List(page, "items") {
			item := row.(Object)
			if cursor := wirejson.Str(item, "detail_cursor"); cursor != "" {
				var raw []byte
				var chunk Object
				for cursor != "" {
					chunk = read(path + "?cursor=" + cursor)
					body, err := base64.StdEncoding.DecodeString(wirejson.Str(chunk, "chunk"))
					if err != nil || len(body) == 0 || len(raw)+len(body) > 1<<20 {
						t.Fatal("invalid detail chunk", err)
					}
					raw = append(raw, body...)
					cursor = wirejson.Str(chunk, "next_page_cursor")
				}
				var err error
				item, err = dal.CollabObject(raw)
				if err != nil || service.Digest(raw) != wirejson.Str(chunk, "digest") || len(wirejson.Str(item, "text")) != 550_000 {
					t.Fatal("invalid reconstructed item", err)
				}
				large++
			}
			if item["kind"] == "message" {
				key := wirejson.Str(item, "work_id")
				if !ids[key] {
					t.Fatal("duplicate or unexpected item", key)
				}
				delete(ids, key)
			}
		}
		cursor := wirejson.Str(page, "next_page_cursor")
		if cursor == "" {
			break
		}
		if pages == 1 {
			l.call("GET", path+"?cursor="+cursor, "daemon-peer", nil, 409)
			l.call("GET", path+"?after=0&cursor="+cursor, "daemon-a", nil, 400)
		}
		page = read(path + "?cursor=" + cursor + "&limit=5")
	}
	if pages < 2 || large != 1 || len(ids) != 0 || page["scan_complete"] != true {
		t.Fatal(pages, large, len(ids))
	}
}

func TestCollabWorkWatermarkSkipsConsumedSpawnAndKeepsLateApproval(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	poll := "/daemons/daemon-a/work"
	request := func(tag string) Object {
		sp := l.write(l.space+"/spawns", l.router, tag, Object{
			"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": tag,
		}, 202)
		return l.call("GET", l.space+"/spawns/"+wirejson.Str(sp, "spawn_id"), "user-a", nil, 200)
	}
	approve := func(sp Object) {
		key := wirejson.Str(sp, "spawn_id")
		l.write("/approvals/"+key, "user-a", key, Object{"decision": "approve", "binding_hash": sp["binding_hash"]}, 200)
	}
	old, late := request("old-spawn"), request("late-spawn")
	approve(old)
	snapshot := l.call("GET", poll, "daemon-a", nil, 200)
	var item Object
	for _, entry := range wirejson.List(snapshot, "items") {
		if entry.(Object)["spawn_id"] == old["spawn_id"] {
			item = entry.(Object)
		}
	}
	if item == nil {
		t.Fatal(snapshot)
	}
	cl := l.write("/claims", "daemon-a", "old-spawn-claim", Object{"work_id": item["work_id"], "daemon_id": "daemon-a"}, 200)
	l.write("/spawns/"+wirejson.Str(old, "spawn_id")+"/consume", "daemon-a", "old-spawn-consume", Object{
		"daemon_instance_id": "instance", "claim_id": cl["claim_id"],
		"approval_ticket": item["approval_ticket"], "binding_hash": old["binding_hash"],
	}, 200)
	approve(late)
	path := fmt.Sprintf("%s?after=%d&limit=1", poll, wirejson.Num(snapshot, "checkpoint_after"))
	page := l.call("GET", path, "daemon-a", nil, 200)
	items := wirejson.List(page, "items")
	if len(items) != 1 || items[0].(Object)["spawn_id"] != late["spawn_id"] {
		t.Fatal("consumed historical spawn displaced a new approval", page)
	}
	// An approved but unconsumed spawn still retries after the high watermark.
	page = l.call("GET", poll+"?after=9999&limit=1", "daemon-a", nil, 200)
	items = wirejson.List(page, "items")
	if len(items) != 1 || items[0].(Object)["spawn_id"] != late["spawn_id"] {
		t.Fatal("watermark lost unconsumed approval", page)
	}
}

func TestControlledTokenCannotCrossMembershipEpoch(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	detach := l.space + "/workers/" + l.workerID + "/detach"
	previous := l.write(detach, l.worker, "same-detach-id", Object{}, 202)
	issue := Object{"role": "worker", "space_id": strings.TrimPrefix(l.space, "/spaces/"),
		"session_id": "terminal", "cwd": "/workspace/project", "attach_proof_hash": service.Digest([]byte("proof"))}
	next := wirejson.Str(l.write("/tokens", "daemon-a", "reattach-token", issue, 200), "token")
	attach := Object{"tool": "codex", "session_id": "terminal", "cwd": "/workspace/project", "attach_proof": "proof",
		"capabilities": Object{"bind_existing": true, "input_busy": true, "exclusive_turn": true}}
	l.write(l.space+"/attachments", l.worker, "stale-attach", attach, 403)
	l.write(detach, next, "premature-detach", Object{}, 403)
	current := l.write(l.space+"/attachments", next, "attach", attach, 201)
	if current["worker_id"] != l.workerID || wirejson.Num(current, "membership_epoch") != wirejson.Num(previous, "membership_epoch")+1 {
		t.Fatal(current)
	}
	l.call("GET", l.space, l.worker, nil, 403)
	l.write(detach, l.worker, "same-detach-id", Object{}, 403)
	l.write(detach, l.worker, "stale-detach", Object{}, 403)
	l.write("/tokens", "daemon-a", "issue-worker", issue, 403)
	issue["membership_epoch"] = previous["membership_epoch"]
	l.write("/tokens", "daemon-a", "stale-renewal", issue, 403)
	issue["membership_epoch"] = current["membership_epoch"]
	l.write("/tokens", "daemon-a", "current-renewal", issue, 200)
	l.call("GET", l.space, next, nil, 200)
	if got := l.write(detach, next, "same-detach-id", Object{}, 202); got["membership_epoch"] != current["membership_epoch"] || got["state"] != "detached" {
		t.Fatal(got)
	}
}

func TestQueuedTaskWakeupOnWorkerRelease(t *testing.T) {
	l := newCollabL1(t)
	l.config.wakeup = true
	l.reopen()
	l.setup()
	task, work := l.task()
	cl := l.write("/claims", "daemon-a", "claim-first", Object{
		"daemon_id": "daemon-a", "work_id": work["work_id"], "session_id": "terminal", "input_busy": false, "exclusive_turn": true,
	}, 200)
	claim := wirejson.Str(cl, "claim_id")
	events := "/claims/" + claim + "/events"
	evidence := Object{"task_id": task["task_id"], "session_id": "terminal", "claim_id": claim, "turn_id": "turn"}
	l.write(events, "daemon-a", "start-first", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
	l.write(l.space+"/tasks", l.router, "dispatch-next", Object{"worker_id": l.workerID, "instruction": "Next", "scope": l.scope}, 202)
	before := l.app.collabHub.wakeup.attempts.Load()
	evidence["state"] = "succeeded"
	l.write(events, "daemon-a", "stop-first", Object{"seq": 2, "kind": "stopped", "evidence": evidence}, 200)
	if got := l.app.collabHub.wakeup.attempts.Load(); got != before+1 {
		t.Fatalf("releasing Worker with a queued task should hint once, got %d attempts after %d", got, before)
	}
}
