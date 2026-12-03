package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/handler/space"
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

func TestCollabDeleteProject(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	space := strings.TrimPrefix(l.space, "/spaces/")
	path := l.space + "/delete"
	if err := l.app.transact(context.Background(), func(tx *sql.Tx) error {
		return dal.CollabSave(tx, dal.Spaces, "another-project", Object{"space_id": "another-project", "owner_id": "owner", "state": "ready"})
	}); err != nil {
		t.Fatal(err)
	}
	_, task := l.task()
	claim := Object{"daemon_id": "daemon-a", "work_id": task["work_id"], "session_id": "terminal", "input_busy": false, "exclusive_turn": true}
	l.write(path, "user-b", "delete", Object{}, 403)
	l.write(path, l.router, "delete", Object{}, 403)
	l.write(path, "user-a", "delete", Object{"extra": true}, 400)
	want := Object{"space_id": space, "deleted": true}
	for _, request := range []string{"delete", "delete", "retry-delete"} {
		if got := l.write(path, "user-a", request, Object{}, 200); !wirejson.Same(got, want) {
			t.Fatal(got)
		}
	}
	l.call("GET", l.space, "user-a", nil, 403)
	l.call("GET", l.space, l.router, nil, 403)
	l.write("/claims", "daemon-a", "task-after-delete", claim, 404)
	if got := l.call("GET", "/spaces", "user-a", nil, 200); len(wirejson.List(got, "items")) != 1 || wirejson.Str(wirejson.List(got, "items")[0].(Object), "space_id") != "another-project" {
		t.Fatal(got)
	}
	if got := l.call("GET", "/daemons/daemon-a/work", "daemon-a", nil, 200); len(wirejson.List(got, "items")) != 0 || len(wirejson.List(got, "claims")) != 0 {
		t.Fatal(got)
	}
	l.reopen()
	l.call("GET", l.space, "user-a", nil, 403)
}

func TestCollabDeleteProjectWaitsForClaimedTask(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	_, item := l.task()
	l.write("/claims", "daemon-a", "task-claim", Object{
		"daemon_id": "daemon-a", "work_id": item["work_id"], "session_id": "terminal",
		"input_busy": false, "exclusive_turn": true,
	}, 200)
	if got := l.write(l.space+"/delete", "user-a", "delete", Object{}, 409); wirejson.Str(got, "code") != "not_ready" {
		t.Fatal(got)
	}
	l.call("GET", l.space, "user-a", nil, 200)
}

func TestCollabL1HTTP(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	out := l.call("GET", "/wake", l.worker, nil, 409)
	if wirejson.Str(out, "code") != "not_ready" || out["ws_wakeup"] != false || out["http_fallback"] != true {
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

func TestCollabL1Spawn(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	message := l.write(l.space+"/messages", "user-a", "scope-spawn", Object{"text": "Review the project"}, 202)
	l.write(l.space+"/spawns", l.router, "foreign-source", Object{
		"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "review", "source_item_id": "missing-item",
	}, 403)
	create := func(req string) (string, Object) {
		b := Object{"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "review", "source_item_id": message["message_id"]}
		sp := l.write(l.space+"/spawns", l.router, req, b, 202)
		key := wirejson.Str(sp, "spawn_id")
		return key, l.call("GET", l.space+"/spawns/"+key, l.router, nil, 200)
	}
	key, sp := create("spawn")
	if again, _ := create("spawn"); again != key {
		t.Fatalf("spawn replay created %s instead of %s", again, key)
	}
	log := wirejson.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items")
	requests := 0
	for _, entry := range log {
		item := entry.(Object)
		if item["kind"] == "spawn_requested" {
			requests++
			if data := wirejson.Obj(item, "data"); data["spawn_id"] != key || !wirejson.Has(data, "created_at") || wirejson.Has(data, "approval_ticket") {
				t.Fatal(data)
			}
		}
	}
	if requests != 1 {
		t.Fatalf("want one pending approval in the conversation, got %d", requests)
	}
	if items := wirejson.List(l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200), "items"); len(items) != 0 {
		t.Fatalf("unapproved spawn was offered to the daemon: %v", items)
	}
	l.reopen()
	l.worker = l.resignWorker("resign-worker-" + l.app.serverEpoch)
	if got := l.call("GET", l.space+"/spawns/"+key, l.worker, nil, 200); wirejson.Str(got, "state") != "pending" || wirejson.Has(got, "approval_ticket") {
		t.Fatal(got)
	}
	if items := wirejson.List(l.call("GET", "/approvals", "user-a", nil, 200), "items"); len(items) != 1 {
		t.Fatal(items)
	}
	l.write("/approvals/"+key, "user-a", "bad-binding", Object{"decision": "approve", "binding_hash": "bad"}, 403)
	l.write("/approvals/"+key, "user-b", "bad-user", Object{"decision": "approve", "binding_hash": sp["binding_hash"]}, 403)
	b := Object{"decision": "approve", "binding_hash": sp["binding_hash"]}
	approved := l.write("/approvals/"+key, "user-a", "approve", b, 200)
	l.write("/approvals/"+key, "user-a", "approve-again", b, 200)
	if wirejson.Str(approved, "state") != "approved" || wirejson.Has(approved, "approval_ticket") {
		t.Fatal(approved)
	}
	l.write("/approvals/"+key, "user-a", "reverse", Object{"decision": "reject", "binding_hash": sp["binding_hash"]}, 409)
	work := l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200)
	if len(wirejson.List(work, "items")) != 1 {
		t.Fatal(work)
	}
	item := wirejson.List(work, "items")[0].(Object)
	claim := l.write("/claims", "daemon-a", "spawn-claim", Object{"daemon_id": "daemon-a", "work_id": item["work_id"]}, 200)
	consume := Object{"daemon_instance_id": "instance-a", "claim_id": claim["claim_id"], "approval_ticket": item["approval_ticket"], "binding_hash": sp["binding_hash"]}
	l.write("/spawns/"+key+"/consume", "daemon-b", "wrong-daemon", consume, 403)
	l.write("/spawns/"+key+"/consume", "daemon-a", "bad-ticket", Object{"daemon_instance_id": "instance-a", "claim_id": claim["claim_id"], "binding_hash": sp["binding_hash"], "approval_ticket": "bad"}, 403)
	launch := l.write("/spawns/"+key+"/consume", "daemon-a", "consume", consume, 200)
	l.write(l.space+"/delete", "user-a", "delete-claimed-spawn", Object{}, 409)
	replay := l.write("/spawns/"+key+"/consume", "daemon-a", "consume-again", consume, 200)
	if wirejson.Str(launch, "launch_id") == "" || replay["launch_id"] != launch["launch_id"] || replay["grant_outcome"] != "already_consumed" {
		t.Fatal(launch)
	}
	l.reopen()
	l.worker = l.resignWorker("resign-worker-" + l.app.serverEpoch)
	if got := l.call("GET", l.space+"/spawns/"+key, l.worker, nil, 200); wirejson.Str(got, "launch_state") != "unknown" {
		t.Fatal(got)
	}
	l.write("/claims/"+l.wakeClaim+"/events", "daemon-a", "resume-router", Object{"seq": 2, "kind": "reconcile", "evidence": Object{
		"session_id": "router-session", "verified": true,
	}}, 200)
	launchPath := "/claims/" + wirejson.Str(claim, "claim_id") + "/events"
	workerStarts := func() []any {
		items := wirejson.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items")
		return slices.DeleteFunc(items, func(item any) bool {
			entry := item.(Object)
			return !wirejson.Enum("started", "bound")(entry["kind"]) || wirejson.Str(wirejson.Obj(entry, "data"), "spawn_id") != key
		})
	}
	if starts := workerStarts(); len(starts) != 0 {
		t.Fatal("worker start announced before host evidence", starts)
	}
	l.write(launchPath, "daemon-a", "spawn-started", Object{"seq": 1, "kind": "started", "evidence": Object{
		"launch_id": launch["launch_id"], "session_id": "spawn-session",
	}}, 200)
	l.write(l.space+"/delete", "user-a", "delete-unbound-spawn", Object{}, 409)
	starts := workerStarts()
	if len(starts) != 1 || wirejson.Str(starts[0].(Object), "kind") != "started" ||
		wirejson.Str(wirejson.Obj(starts[0].(Object), "data"), "session_name") != "reviewer" ||
		wirejson.Has(wirejson.Obj(starts[0].(Object), "data"), "evidence") {
		t.Fatal("expected one public worker launch with the session name", starts)
	}
	spawnWorker := wirejson.Str(l.write("/tokens", "daemon-a", "spawn-worker-token", Object{
		"role": "worker", "space_id": sp["space_id"], "session_id": "spawn-session", "cwd": sp["cwd"], "attach_proof_hash": service.Digest([]byte("spawn-proof")),
	}, 200), "token")
	worker := l.write(l.space+"/attachments", spawnWorker, "attach-spawn", Object{
		"tool": "codex", "session_id": "spawn-session", "cwd": sp["cwd"], "attach_proof": "spawn-proof",
		"capabilities": Object{"bind_existing": true, "input_busy": true, "exclusive_turn": true},
	}, 201)
	bound := Object{"seq": 2, "kind": "bound", "evidence": Object{
		"launch_id": launch["launch_id"], "session_id": "spawn-session", "worker_id": worker["worker_id"],
	}}
	for _, req := range []string{"spawn-bound", "spawn-bound-replay"} {
		l.write(launchPath, "daemon-a", req, bound, 200)
	}
	if starts := workerStarts(); len(starts) != 1 {
		t.Fatal("worker binding duplicated the start event", starts)
	}
	visible := l.call("GET", l.space+"/spawns/"+key, l.worker, nil, 200)
	if visible["worker_id"] != worker["worker_id"] || wirejson.Str(visible, "launch_state") != "started" {
		t.Fatal(visible)
	}
	people := wirejson.List(l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200), "workers")
	spawned := slices.IndexFunc(people, func(person any) bool {
		return person.(Object)["worker_id"] == worker["worker_id"]
	})
	if spawned < 0 || people[spawned].(Object)["session_name"] != "reviewer" {
		t.Fatal("missing bound member with reviewer role")
	}
	l.router = l.rewake("spawn-rewake")
	entries := wirejson.List(l.call("GET", l.space+"/inbox", l.router, nil, 200), "items")
	ready := 0
	for _, entry := range entries {
		item := entry.(Object)
		if item["kind"] != "worker_ready" {
			continue
		}
		ready++
		data := wirejson.Obj(item, "data")
		if data["spawn_id"] != key || data["worker_id"] != worker["worker_id"] ||
			data["source_item_id"] != message["message_id"] || data["reason"] != "review" {
			t.Fatal(data)
		}
	}
	if ready != 1 {
		t.Fatalf("want one Worker ready notice after bound replay, got %d", ready)
	}
	for _, entry := range wirejson.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items") {
		if entry.(Object)["kind"] == "worker_ready" {
			t.Fatal("internal notice appeared in the workbench", entry)
		}
	}
	key2, sp2 := create("reject")
	l.write("/approvals/"+key2, "user-a", "reject", Object{"decision": "reject", "binding_hash": sp2["binding_hash"]}, 200)
	l.write("/spawns/"+key2+"/consume", "daemon-a", "rejected-consume", consume, 403)
	key3, sp3 := create("expire")
	*l.now = l.now.Add(30 * time.Minute)
	l.write("/approvals/"+key3, "user-a", "expire", Object{"decision": "approve", "binding_hash": sp3["binding_hash"]}, 410)
	l.write("/workbench/approvals/"+key3, "user-a", "workbench-expire", Object{"decision": "approve", "binding_hash": sp3["binding_hash"]}, 410)
	l.write("/spawns/"+key+"/consume", "daemon-a", "consume", consume, 403)
	l.call("GET", l.space, l.worker, nil, 403)
	l.write(l.space+"/delete", "user-a", "delete-after-spawn-bound", Object{}, 200)
}

func TestCollabL1SpaceSpawnAutoApproval(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	other := *l
	other.setupSpace("-other")
	request := func(project *collabL1, tag, state string) Object {
		t.Helper()
		response := project.write(project.space+"/spawns", project.router, tag, Object{
			"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": tag,
		}, 202)
		if response["state"] != state {
			t.Fatal(response)
		}
		return response
	}
	preference := func(project *collabL1, prefix string) any {
		t.Helper()
		return wirejson.Obj(project.call("GET", prefix+project.space, "user-a", nil, 200), "space")["auto_approve_spawn"]
	}
	pending := request(l, "remember", "pending")
	old := request(l, "already-pending", "pending")
	key := wirejson.Str(pending, "spawn_id")
	view := l.call("GET", l.space+"/spawns/"+key, "user-a", nil, 200)
	decision := Object{"decision": "approve", "binding_hash": view["binding_hash"], "auto_approve_spawn": true}
	l.write("/approvals/"+key, "user-b", "wrong-owner", decision, 403)
	l.write("/workbench/approvals/"+key, "user-a", "reject-and-remember", Object{
		"decision": "reject", "binding_hash": view["binding_hash"], "auto_approve_spawn": true,
	}, 400)
	if preference(l, "") == true {
		t.Fatal("failed decisions changed the preference")
	}
	l.write("/workbench/approvals/"+key, "user-a", "enable-auto", decision, 200)
	if preference(l, "/workbench") != true || preference(&other, "") == true {
		t.Fatal("preference did not persist independently by space")
	}
	var stored bool
	if err := l.app.db.QueryRow("SELECT json_extract(data, '$.auto_approve_spawn') FROM collab_space WHERE id=?",
		strings.TrimPrefix(l.space, "/spaces/")).Scan(&stored); err != nil || !stored {
		t.Fatalf("stored preference = %v, error = %v", stored, err)
	}
	otherPending := request(&other, "other-spawn", "pending")
	auto := request(l, "auto-spawn", "approved")
	autoKey := wirejson.Str(auto, "spawn_id")
	if !wirejson.Same(auto, request(l, "auto-spawn", "approved")) {
		t.Fatal("spawn replay changed the response")
	}
	markers := map[string]int{}
	for _, raw := range wirejson.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items") {
		e := raw.(Object)
		data := wirejson.Obj(e, "data")
		if data["spawn_id"] == autoKey && data["auto_approved"] == true {
			markers[wirejson.Str(e, "kind")]++
		}
	}
	if markers["spawn_requested"] != 1 || markers["spawn"] != 1 {
		t.Fatal(markers)
	}
	for _, prefix := range []string{"", "/workbench"} {
		items := wirejson.List(l.call("GET", prefix+"/approvals", "user-a", nil, 200), "items")
		if len(items) != 2 || !slices.ContainsFunc(items, func(item any) bool {
			return item.(Object)["spawn_id"] == old["spawn_id"]
		}) {
			t.Fatal(items)
		}
	}
	disable := l.space + "/spawn-auto-approval/disable"
	l.write(disable, l.router, "router-disable", Object{}, 403)
	l.write("/workbench"+disable, "user-b", "other-disable", Object{}, 403)
	l.write("/workbench"+disable, "user-a", "disable-auto", Object{}, 200)
	l.write(disable, "user-a", "disable-auto", Object{}, 200)
	l.write("/approvals/"+key, "user-a", "enable-auto", decision, 200)
	l.write("/approvals/"+key, "user-a", "new-decision-on-approved", decision, 409)
	if preference(l, "") != false {
		t.Fatal("replaying approval after disable re-enabled the preference")
	}
	request(l, "manual-again", "pending")
	request(l, "auto-spawn", "approved")
	enable := other.space + "/spawn-auto-approval/enable"
	other.write(enable, "user-b", "other-enable", Object{}, 403)
	other.write(enable, "user-a", "invalid-enable", Object{"auto_approve_spawn": true}, 400)
	if preference(&other, "") == true {
		t.Fatal("failed writes changed the preference")
	}
	enabled := other.write("/workbench"+enable, "user-a", "settings-enable", Object{}, 200)
	if enabled["auto_approve_spawn"] != true || enabled["space_id"] != strings.TrimPrefix(other.space, "/spaces/") {
		t.Fatal(enabled)
	}
	if again := other.write(enable, "user-a", "enable-again", Object{}, 200); !wirejson.Same(again, enabled) {
		t.Fatal(again)
	}
	otherKey := wirejson.Str(otherPending, "spawn_id")
	if pending := other.call("GET", other.space+"/spawns/"+otherKey, "user-a", nil, 200); pending["state"] != "pending" {
		t.Fatal(pending)
	}
	request(&other, "settings-auto-spawn", "approved")
	other.write(other.space+"/spawn-auto-approval/disable", "user-a", "settings-disable", Object{}, 200)
	if replay := other.write(enable, "user-a", "settings-enable", Object{}, 200); !wirejson.Same(replay, enabled) {
		t.Fatal(replay)
	}
	if preference(&other, "") != false {
		t.Fatal("replaying enable changed the preference after disable")
	}
	request(&other, "settings-manual-spawn", "pending")
	page := l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200)
	for _, raw := range wirejson.List(page, "items") {
		item := raw.(Object)
		if item["spawn_id"] != autoKey {
			continue
		}
		grant := l.write("/spawns/"+autoKey+"/consume", "daemon-a", "auto-consume", l.spawnConsume(item), 200)
		if grant["grant_outcome"] != "granted" || grant["launch_state"] != "claimed" {
			t.Fatal(grant)
		}
		l.reopen()
		if preference(l, "/workbench") != false {
			t.Fatal("disabled preference was lost after restart")
		}
		return
	}
	t.Fatal("automatic approval did not produce consumable daemon work", page)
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

func (l *collabL1) approvedSpawn() (string, Object, Object) {
	l.t.Helper()
	sp := l.write(l.space+"/spawns", l.router, "create-approved", Object{
		"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "private-spawn-message",
	}, 202)
	key := wirejson.Str(sp, "spawn_id")
	path := l.space + "/spawns/" + key
	view := l.call("GET", path, l.router, nil, 200)
	l.write("/approvals/"+key, "user-a", "approve", Object{"decision": "approve", "binding_hash": view["binding_hash"]}, 200)
	return key, view, wirejson.List(l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200), "items")[0].(Object)
}

func (l *collabL1) spawnConsume(item Object) Object {
	l.t.Helper()
	claim := l.write("/claims", "daemon-a", "new-spawn-claim", Object{"work_id": item["work_id"], "daemon_id": "daemon-a"}, 200)
	return Object{"daemon_instance_id": "instance-a", "claim_id": claim["claim_id"], "binding_hash": item["binding_hash"], "approval_ticket": item["approval_ticket"]}
}

func TestCollabL1SpawnGrantAcrossDaemonInstances(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	key, _, first := l.approvedSpawn()
	second := wirejson.List(l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200), "items")[0].(Object)
	if !wirejson.Same(first, second) {
		t.Fatal("different work")
	}
	path := "/spawns/" + key + "/consume"
	body := l.spawnConsume(first)
	initial := l.write(path, "daemon-a", "consume-shared-id", body, 200)
	if initial["grant_outcome"] != "granted" || !wirejson.ID(initial["launch_id"]) {
		t.Fatal(initial)
	}
	for _, request := range []string{"consume-shared-id", "consume-replay"} {
		got := l.write(path, "daemon-a", request, body, 200)
		if got["grant_outcome"] != "already_consumed" || got["launch_id"] != initial["launch_id"] {
			t.Fatal(got)
		}
	}
	body["daemon_instance_id"] = "instance-b"
	got := l.write(path, "daemon-a", "consume-shared-id", body, 200)
	if got["grant_outcome"] != "already_consumed" || got["launch_id"] != initial["launch_id"] {
		t.Fatal(got)
	}
	for table, row := range map[string]string{"collab_spawn": key, "collab_claim": wirejson.Str(body, "claim_id")} {
		var instance string
		if err := l.app.db.QueryRow("SELECT json_extract(data,'$.daemon_instance_id') FROM "+table+" WHERE id=?", row).Scan(&instance); err != nil || instance != "instance-a" {
			t.Fatal(table, instance, err)
		}
	}
	l.reopen()
	got = l.write(path, "daemon-a", "consume-shared-id", body, 200)
	if got["grant_outcome"] != "unknown" || got["launch_id"] != initial["launch_id"] {
		t.Fatal(got)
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

func TestCollabL1ApprovedTicketExpiresBeforeConsumption(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	key, _, item := l.approvedSpawn()
	body := l.spawnConsume(item)
	path := l.space + "/spawns/" + key
	assertState := func(ticket string) {
		t.Helper()
		view := l.call("GET", path, l.worker, nil, 200)
		if view["state"] != "approved" || view["ticket_state"] != ticket || view["launch_state"] != "not_started" {
			t.Fatal(view)
		}
	}
	assertState("available")
	*l.now = l.now.Add(service.TokenTTL)
	// Reissue just the viewing credential so its expiry does not mask the ticket state.
	l.worker = wirejson.Str(l.write("/tokens", "daemon-a", "refresh-viewer", Object{
		"role": "worker", "space_id": l.space[len("/spaces/"):], "session_id": "terminal", "cwd": "/workspace/project",
		"attach_proof_hash": service.Digest([]byte("proof")),
	}, 200), "token")
	assertState("expired")
	l.write("/spawns/"+key+"/consume", "daemon-a", "expired-ticket", body, 403)
	l.reopen()
	l.worker = l.resignWorker("resign-expired-viewer")
	assertState("expired")
}

func TestCollabL1OperationalLogRedaction(t *testing.T) {
	l := newCollabL1(t)
	var buffer bytes.Buffer
	l.app.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	l.setup()
	key, _, item := l.approvedSpawn()
	body := l.spawnConsume(item)
	l.write("/spawns/"+key+"/consume", "daemon-a", "private-request-id", body, 200)
	l.call("GET", l.space, "private-forged-bearer", nil, 403)
	if _, err := l.app.db.Exec("DROP TABLE collab_token"); err != nil {
		t.Fatal(err)
	}
	l.call("GET", l.space, "private-storage-error-bearer", nil, 503)
	raw := buffer.String()
	for _, secret := range []string{l.router, l.worker, "daemon-a", "user-a", key, l.wakeClaim, "private-request-id",
		wirejson.Str(item, "approval_ticket"), "private-forged-bearer", "private-spawn-message", "/workspace/project", "/v1/collab", "approval_ticket", "Authorization", "no such table", "private-storage-error-bearer"} {
		if strings.Contains(raw, secret) {
			t.Fatal("sensitive value in log")
		}
	}
	for _, operation := range []string{"authenticate", "claim", "consume", "start"} {
		if !strings.Contains(raw, `"operation":"`+operation+`"`) {
			t.Fatal(operation)
		}
	}
	for _, field := range []string{"stage", "result", "reason", "elapsed_ms", "space_id_hash", "claim_id_hash", "spawn_id_hash", "daemon_id_hash", "request_id_hash"} {
		if !strings.Contains(raw, `"`+field+`":`) {
			t.Fatal(field)
		}
	}
}

func TestCollabL1TaskUnknownKeepsRouterAvailable(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	_, listener := startDaemonTestServer(t, l.app, 0)
	dialDaemonTest(t, listener, "daemon-a", "/daemons/daemon-a/connect", nil, 101)
	waitDaemonActivity(t, l.app, "online")

	spaceID := strings.TrimPrefix(l.space, "/spaces/")
	registrationHash := service.Digest([]byte("cooperative-proof"))
	member := l.write(l.space+"/cooperative-registrations", "daemon-a", "register-while-ready", Object{
		"session_id": "cs_recovery", "cwd": "/workspace/project", "display_name": "Cooperative Worker",
		"registration_hash": registrationHash,
	}, 200)
	cooperative := l.space + "/workers/" + wirejson.Str(member, "worker_id")
	workerToken := wirejson.Str(l.write("/tokens", "daemon-a", "issue-cooperative-token", Object{
		"role": "worker", "attach_mode": "cooperative", "space_id": spaceID, "session_id": "cs_recovery",
		"membership_epoch": member["membership_epoch"], "registration_hash": registrationHash,
	}, 200), "token")

	task, work := l.task()
	claim := l.write("/claims", "daemon-a", "claim-task", Object{
		"daemon_id": "daemon-a", "work_id": work["work_id"], "session_id": "terminal", "input_busy": false, "exclusive_turn": true,
	}, 200)
	events := "/claims/" + wirejson.Str(claim, "claim_id") + "/events"
	evidence := Object{"task_id": task["task_id"], "claim_id": claim["claim_id"], "session_id": "terminal", "turn_id": "turn"}
	l.write(events, "daemon-a", "start-task", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
	l.write(events, "daemon-a", "lose-task", Object{"seq": 2, "kind": "unknown", "evidence": evidence}, 200)
	l.write(events, "daemon-a", "lose-task-again", Object{"seq": 3, "kind": "unknown", "evidence": evidence}, 200)

	overview := l.call("GET", "/workbench"+l.space, "user-a", nil, 200)
	if wirejson.Obj(overview, "space")["state"] != "unknown" || overview["router_activity_state"] != "online" {
		t.Fatal(overview)
	}
	l.call("GET", l.space+"/log", l.router, nil, 200)
	refreshed := wirejson.Str(l.write("/tokens", "daemon-a", "refresh-router-during-task-unknown", Object{
		"role": "router", "space_id": strings.TrimPrefix(l.space, "/spaces/"), "claim_id": l.wakeClaim,
	}, 200), "token")
	message := l.write(l.space+"/messages", "user-a", "ask-while-unknown", Object{"text": "what happened?"}, 202)
	item := wirejson.Str(message, "message_id")
	l.call("GET", l.space+"/inbox/"+item, refreshed, nil, 200)
	l.write(l.space+"/inbox/"+item+"/ack", refreshed, "ack-while-unknown", Object{}, 200)
	l.write(l.space+"/messages/"+item+"/replies", refreshed, "reply-while-unknown", Object{"text": "Worker execution is being verified."}, 202)
	const messageText = "Please check your session."
	notice := l.write(cooperative+"/messages", refreshed, "send-while-unknown", Object{"text": messageText}, 202)
	path := cooperative + "/inbox/" + wirejson.Str(notice, "work_id")
	detail := wirejson.Obj(l.call("GET", path, workerToken, nil, 200), "data")
	if detail["sender_role"] != "router" || detail["text"] != messageText {
		t.Fatal(detail)
	}
	dispatch := Object{"worker_id": l.workerID, "instruction": "new task", "scope": l.scope}
	l.write(l.space+"/tasks", refreshed, "blocked-dispatch", dispatch, 409)
	l.write(l.space+"/spawns", refreshed, "blocked-spawn", Object{
		"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "blocked",
	}, 409)

	evidence["state"], evidence["verified"] = "succeeded", true
	l.write(events, "daemon-a", "reconcile-task", Object{"seq": 4, "kind": "reconcile", "evidence": evidence}, 200)
	if l.state() != "ready" {
		t.Fatal(l.state())
	}
	l.call("GET", l.space+"/log", l.router, nil, 200)
	l.write(l.space+"/tasks", refreshed, "dispatch-after-settlement", dispatch, 202)
}

type gatedCollabBody struct {
	reader  *bytes.Reader
	reading chan struct{}
	ready   chan struct{}
	once    sync.Once
}

func (b *gatedCollabBody) Read(p []byte) (int, error) {
	b.once.Do(func() {
		close(b.reading)
		<-b.ready
	})
	return b.reader.Read(p)
}

func TestCollabL1SlowBodyAndSpawnDeadline(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	key, _, item := l.approvedSpawn()
	payload := l.spawnConsume(item)
	payload["request_id"] = "slow-consume"
	body := &gatedCollabBody{reader: bytes.NewReader(wirejson.JSONBytes(payload)), reading: make(chan struct{}), ready: make(chan struct{})}
	r := httptest.NewRequest("POST", collabURL+"/spawns/"+key+"/consume", body)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer daemon-a")
	slow := httptest.NewRecorder()
	slowDone := make(chan struct{})
	shortDone := make(chan struct{})
	short := httptest.NewRecorder()
	var release sync.Once
	unblock := func() { release.Do(func() { close(body.ready) }) }
	go func() {
		defer close(slowDone)
		l.app.ServeHTTP(slow, r)
	}()
	defer func() { unblock(); <-slowDone }()
	select {
	case <-body.reading:
	case <-time.After(3 * time.Second):
		t.Fatal("consume did not read its request body")
	}

	shortReq := httptest.NewRequest("GET", collabURL+"/approvals", nil)
	shortReq.Header.Set("Authorization", "Bearer user-a")
	go func() {
		defer close(shortDone)
		l.app.ServeHTTP(short, shortReq)
	}()
	defer func() { unblock(); <-shortDone }()
	select {
	case <-shortDone:
		l.expect(short, 200)
	case <-time.After(3 * time.Second):
		t.Fatal("slow request body blocked a concurrent transaction")
	}
	// Closing the body gate synchronizes the clock update with the slow request.
	*l.now = l.now.Add(service.TokenTTL)
	unblock()
	<-slowDone
	l.expect(slow, 403)
	view := l.call("GET", "/approvals", "user-a", nil, 200)
	if len(wirejson.List(view, "items")) != 0 || strings.Contains(slow.Body.String(), "granted") {
		t.Fatal("expired consume granted")
	}
	var launchState string
	err := l.app.db.QueryRow("SELECT json_extract(data,'$.launch_state') FROM collab_spawn WHERE id=?", key).Scan(&launchState)
	if err != nil || launchState != "not_started" {
		t.Fatal(launchState, err)
	}
}

func TestCollabL1WorkbenchUserRoutes(t *testing.T) {
	l := newCollabL1(t)
	const wb = "/workbench"
	if items := wirejson.List(l.call("GET", wb+"/spaces", "user-a", nil, 200), "items"); items == nil || len(items) != 0 {
		t.Fatal(items)
	}
	l.call("GET", wb+"/spaces", "forged", nil, 403)
	l.setup()
	spaceID := strings.TrimPrefix(l.space, "/spaces/")
	task, work := l.task()
	taskID := wirejson.Str(task, "task_id")
	taskPath := l.space + "/tasks/" + taskID
	claim := l.write("/claims", "daemon-a", "workbench-claim", Object{
		"daemon_id": "daemon-a", "work_id": work["work_id"], "session_id": "terminal", "input_busy": false, "exclusive_turn": true,
	}, 200)
	events := "/claims/" + wirejson.Str(claim, "claim_id") + "/events"
	evidence := Object{"task_id": taskID, "claim_id": claim["claim_id"], "session_id": "terminal", "turn_id": "turn"}
	l.write(events, "daemon-a", "workbench-start", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
	taskToken := wirejson.Str(l.write("/tokens", "daemon-a", "workbench-token", Object{
		"role": "worker", "session_id": "terminal", "space_id": spaceID, "task_id": taskID, "claim_id": claim["claim_id"],
		"cwd": "/workspace/project", "attach_proof_hash": service.Digest([]byte("proof")),
	}, 200), "token")
	blob := []byte("private-artifact-bytes")
	l.write(taskPath+"/artifacts", taskToken, "workbench-artifact", Object{
		"artifact_id": "file", "hash": service.Digest(blob), "size": len(blob), "type": "text/plain",
	}, 201)
	l.expect(l.request("PUT", collabURL+taskPath+"/artifacts/file", taskToken, "application/octet-stream", blob), 204)
	evidence["state"], evidence["arbitrary_nested"] = "succeeded", Object{"token": l.router, "approval_ticket": "private-injected"}
	l.write(taskPath+"/reports", taskToken, "workbench-result", Object{
		"seq": 1, "kind": "result", "summary": "finished work", "artifact_ids": []string{"file"}, "evidence": evidence,
	}, 200)

	sp := l.write(l.space+"/spawns", l.router, "workbench-spawn", Object{
		"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "review",
	}, 202)
	spawnID := wirejson.Str(sp, "spawn_id")
	spawnPath := l.space + "/spawns/" + spawnID
	pending := wirejson.List(l.call("GET", wb+"/approvals", "user-a", nil, 200), "items")
	if len(pending) != 1 || wirejson.Str(pending[0].(Object), "spawn_id") != spawnID {
		t.Fatal(pending)
	}
	view := l.call("GET", wb+spawnPath, "user-a", nil, 200)
	approve := Object{"binding_hash": view["binding_hash"], "decision": "approve"}
	l.write(wb+"/approvals/"+spawnID, "user-b", "cross-approval", approve, 403)
	l.write(wb+"/approvals/"+spawnID, "user-a", "bad-binding", Object{"binding_hash": "bad", "decision": "approve"}, 403)
	approved := l.write(wb+"/approvals/"+spawnID, "user-a", "workbench-approve", approve, 200)
	if approved["state"] != "approved" || approved["launch_state"] != "not_started" ||
		!wirejson.Same(approved, l.write(wb+"/approvals/"+spawnID, "user-a", "workbench-approve", approve, 200)) {
		t.Fatal(approved)
	}
	l.write(wb+"/approvals/"+spawnID, "user-a", "workbench-reject", Object{"binding_hash": view["binding_hash"], "decision": "reject"}, 409)
	liveView := l.call("GET", wb+spawnPath, "user-a", nil, 200)
	if !wirejson.Same(approved, liveView) {
		t.Fatal(liveView)
	}

	question := l.write(l.space+"/questions", l.worker, "workbench-question", Object{"text": "continue?"}, 202)
	item := wirejson.Str(question, "work_id")
	replyPath := l.space + "/inbox/" + item + "/replies"
	l.write(wb+l.space+"/messages", "user-a", "invalid-message", Object{"text": "hello", "role": "router"}, 400)
	msg := l.write(wb+l.space+"/messages", "user-a", "workbench-message", Object{"text": "hello"}, 202)
	if !wirejson.Same(msg, l.write(l.space+"/messages", "user-a", "workbench-message", Object{"text": "hello"}, 202)) {
		t.Fatal("message replay differs")
	}
	l.write(wb+l.space+"/messages", "user-a", "workbench-message", Object{"text": "different"}, 409)
	reply := l.write(wb+replyPath, "user-a", "workbench-reply", Object{"text": "yes"}, 202)
	if reply["item_id"] != item || !wirejson.Same(reply, l.write(wb+replyPath, "user-a", "workbench-reply", Object{"text": "yes"}, 202)) {
		t.Fatal(reply)
	}
	l.write(wb+replyPath, "user-a", "duplicate-reply", Object{"text": "yes"}, 409)
	l.write(wb+l.space+"/inbox/missing/replies", "user-a", "missing-reply", Object{"text": "yes"}, 404)
	l.write(wb+l.space+"/inbox/"+l.wakeClaim+"/replies", "user-a", "wake-reply", Object{"text": "yes"}, 409)

	listing := wirejson.List(l.call("GET", wb+"/spaces", "user-a", nil, 200), "items")
	if len(listing) != 1 || listing[0].(Object)["project_id"] != spaceID {
		t.Fatal(listing)
	}
	if other := wirejson.List(l.call("GET", wb+"/spaces", "user-b", nil, 200), "items"); other == nil || len(other) != 0 {
		t.Fatal(other)
	}
	overview := l.call("GET", wb+l.space, "user-a", nil, 200)
	tasks := wirejson.List(l.call("GET", wb+l.space+"/tasks", "user-a", nil, 200), "items")
	detail := l.call("GET", wb+taskPath, "user-a", nil, 200)
	assets := wirejson.List(l.call("GET", wb+l.space+"/artifacts", "user-a", nil, 200), "artifacts")
	workers := wirejson.List(l.call("GET", wb+l.space+"/workers", "user-a", nil, 200), "workers")
	if len(tasks) != 1 || !wirejson.Same(tasks, wirejson.List(overview, "tasks")) || !wirejson.Same(tasks[0], detail["task"]) ||
		wirejson.Str(wirejson.Obj(detail, "result"), "summary") != "finished work" || len(assets) != 1 ||
		assets[0].(Object)["published"] != true || !wirejson.Same(assets, wirejson.List(detail, "artifacts")) ||
		len(workers) != 1 || workers[0].(Object)["activity_state"] != "offline" ||
		wirejson.Has(workers[0].(Object), "activity_reason") {
		t.Fatal("incorrect task, artifact or Worker projections")
	}
	log := l.call("GET", wb+l.space+"/log?after=0", "user-a", nil, 200)
	stream := wirejson.List(log, "items")
	kinds := map[string]int{}
	for _, entry := range stream {
		kinds[wirejson.Str(entry.(Object), "kind")]++
	}
	if kinds["message"] != 1 || kinds["reply"] != 2 ||
		len(wirejson.List(l.call("GET", fmt.Sprintf("%s/log?after=%d", wb+l.space, wirejson.Num(stream[len(stream)-1].(Object), "cursor")), "user-a", nil, 200), "items")) != 0 {
		t.Fatal("unexpected stream events or cursor")
	}
	l.call("GET", wb+l.space+"/log?after=0&after=1", "user-a", nil, 400)
	raw := string(wirejson.JSONBytes([]any{listing, overview, tasks, detail, assets, workers, pending, view, approved, log, msg, reply}))
	for _, secret := range []string{l.router, l.worker, taskToken, "approval_ticket", "private-injected", "controller_grant", string(blob)} {
		if secret == "" || strings.Contains(raw, secret) {
			t.Fatal("workbench exposed private data")
		}
	}

	// A different project belonging to the same user tests resource binding separately from ownership.
	otherID := "other-space"
	err := l.app.transact(t.Context(), func(tx *sql.Tx) error {
		return dal.CollabSave(tx, dal.Spaces, otherID, Object{"space_id": otherID, "owner_id": "owner", "state": "ready"})
	})
	if err != nil {
		t.Fatal(err)
	}
	l.config.collab[service.Digest([]byte("expired-user"))] = Object{"role": "user", "subject": "owner", "expires_at": json.Number(fmt.Sprint(l.now.UnixMilli()))}
	for _, path := range []string{l.space, l.space + "/log", l.space + "/tasks", taskPath, l.space + "/workers", l.space + "/artifacts", spawnPath} {
		l.call("GET", wb+path, "user-b", nil, 403)
	}
	for _, bearer := range []string{"user-b", "forged", "", "expired-user", l.router, l.worker, "daemon-a"} {
		l.write(wb+l.space+"/messages", bearer, "denied-write", Object{"text": "deny"}, 403)
		l.write(wb+replyPath, bearer, "denied-write", Object{"text": "deny"}, 403)
	}
	l.call("GET", wb+"/spaces", "expired-user", nil, 403)
	l.call("GET", wb+"/spaces/"+otherID+"/tasks/"+taskID, "user-a", nil, 403)
	l.call("GET", wb+"/spaces/"+otherID+"/spawns/"+spawnID, "user-a", nil, 403)
	l.write(wb+"/spaces/"+otherID+"/inbox/"+item+"/replies", "user-a", "denied-write", Object{"text": "deny"}, 403)
	cookieRequest := httptest.NewRequest("POST", collabURL+wb+l.space+"/messages", bytes.NewReader(wirejson.JSONBytes(Object{"request_id": "denied-write", "text": "deny"})))
	cookieRequest.Header.Set("Authorization", "Bearer user-a")
	cookieRequest.Header.Set("Content-Type", "application/json")
	cookieRequest.Header.Set("Cookie", observerCookie+"=test")
	cookieResponse := httptest.NewRecorder()
	l.app.ServeHTTP(cookieResponse, cookieRequest)
	l.expect(cookieResponse, 403)
	var writes, eventsCount int
	err = l.app.db.QueryRow("SELECT (SELECT count(*) FROM collab_request WHERE request_id IN ('denied-write','cross-approval','bad-binding')), (SELECT count(*) FROM collab_event WHERE kind IN ('message','reply'))").Scan(&writes, &eventsCount)
	if err != nil || writes != 0 || eventsCount != 3 {
		t.Fatal(writes, eventsCount, err)
	}
}

func TestCollabL1LoopbackWorkbench(t *testing.T) {
	l := newCollabL1(t)
	for _, principal := range l.config.collab {
		if principal["owner_id"] == "owner" {
			principal["owner_id"] = "local-user"
		}
		if principal["subject"] == "owner" {
			principal["subject"] = "local-user"
		}
	}
	l.setup()
	spawn := l.write(l.space+"/spawns", l.router, "local-spawn", Object{
		"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "Bearer user-a",
	}, 202)
	approvalPath := "/workbench/approvals/" + wirejson.Str(spawn, "spawn_id")
	request := func(method, path, host, boundIP string, header http.Header, body Object, status int) Object {
		t.Helper()
		req := httptest.NewRequest(method, "http://"+host+collabURL+path, bytes.NewReader(wirejson.JSONBytes(body)))
		req.Header = header
		if body != nil && req.Header.Get("Content-Type") == "" {
			req.Header.Set("Content-Type", "application/json")
		}
		ctx := space.WorkbenchListenerContext(req.Context(), &net.TCPAddr{IP: net.ParseIP(boundIP), Port: 8787})
		// On a wildcard listener net/http still exposes a loopback connection address.
		ctx = context.WithValue(ctx, http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8787})
		w := httptest.NewRecorder()
		l.app.ServeHTTP(w, req.WithContext(ctx))
		l.expect(w, status)
		out, err := dal.CollabObject(w.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const host, loopback = "127.0.0.1:8787", "127.0.0.1"
	for _, pair := range [][2]string{{host, loopback}, {"localhost:8787", loopback}, {"[::1]:8787", "::1"}} {
		items := wirejson.List(request("GET", "/workbench/spaces", pair[0], pair[1], http.Header{}, nil, 200), "items")
		if len(items) != 1 {
			t.Fatal(items)
		}
	}
	for _, authorization := range []string{"Bearer " + l.router, "Bearer " + l.worker, "Bearer daemon-a", "Bearer invalid", ""} {
		request("GET", "/workbench/approvals", host, loopback, http.Header{"Authorization": {authorization}}, nil, 403)
	}
	request("GET", "/spaces", host, loopback, http.Header{}, nil, 403)
	request("GET", "/workbench/spaces", host, "0.0.0.0", http.Header{}, nil, 403)
	request("GET", "/workbench/spaces", "external.example:8787", loopback, http.Header{}, nil, 403)
	request("GET", "/workbench/spaces", host, "0.0.0.0", http.Header{"Authorization": {"Bearer user-a"}}, nil, 200)
	request("GET", "/workbench/spaces", host, loopback, http.Header{"Cookie": {observerCookie + "=sample"}}, nil, 403)
	items := wirejson.List(request("GET", "/workbench/approvals", host, loopback, http.Header{}, nil, 200), "items")
	if len(items) != 1 || strings.Contains(wirejson.Str(items[0].(Object), "reason"), "user-a") {
		t.Fatal(items)
	}
	binding := items[0].(Object)["binding_hash"]
	decision := Object{"request_id": "local-approval", "decision": "approve", "binding_hash": binding}
	sameOrigin := http.Header{"Origin": {"http://" + host}}
	l.app.workbenchSessions = func(ctx context.Context, space, session string) (Object, string) {
		if space != strings.TrimPrefix(l.space, "/spaces/") {
			t.Fatalf("local session request for unauthorized project %q", space)
		}
		return Object{"session_id": session}, ""
	}
	listSessions := "/workbench" + l.space + "/local-sessions"
	sessionBody := Object{"request_id": "inventory"}
	request("POST", listSessions, host, loopback, http.Header{}, sessionBody, 403)
	request("POST", listSessions, host, "0.0.0.0", sameOrigin, sessionBody, 403)
	request("POST", listSessions, host, loopback, http.Header{"Origin": {"http://" + host}, "Authorization": {"Bearer user-a"}}, sessionBody, 403)
	request("POST", listSessions, host, loopback, sameOrigin, sessionBody, 200)
	session := "cs_" + strings.Repeat("a", 64)
	attached := request("POST", listSessions+"/attach", host, loopback, sameOrigin, Object{"request_id": "attach", "session_id": session}, 200)
	if attached["session_id"] != session {
		t.Fatal(attached)
	}
	request("POST", listSessions+"/attach", host, loopback, sameOrigin, Object{"request_id": "attach", "session_id": "../bad"}, 400)
	commandPath := "/workbench" + l.space + "/router/command-approval"
	decisions := map[string]string{
		"approve": "approved", "reject": "rejected", "approve_session": "session_approved", "revoke_session": "session_revoked",
	}
	var confirmations int
	l.app.workbenchRouterApproval = func(ctx context.Context, space string, body Object) (Object, int) {
		if space != strings.TrimPrefix(l.space, "/spaces/") {
			t.Fatalf("command approval request for unexpected project %q", space)
		}
		if body["action"] == "status" {
			return Object{"pending": nil}, 200
		}
		state := decisions[wirejson.Str(body, "action")]
		if state == "" || body["id"] != "command-a" {
			t.Fatalf("unexpected command approval request: %v", body)
		}
		confirmations++
		return Object{"state": state}, 200
	}
	request("GET", commandPath, host, loopback, http.Header{}, nil, 200)
	confirm := Object{"request_id": "confirm-command", "id": "command-a", "action": "approve"}
	request("POST", commandPath, host, loopback, http.Header{}, confirm, 403)
	request("POST", commandPath, host, "0.0.0.0", sameOrigin, confirm, 403)
	request("POST", commandPath, host, loopback, sameOrigin, Object{"request_id": "invalid-command", "id": "command-a", "action": "status"}, 400)
	for action, want := range decisions {
		body := Object{"request_id": "confirm-" + action, "id": "command-a", "action": action}
		if got := request("POST", commandPath, host, loopback, sameOrigin, body, 200); got["state"] != want {
			t.Fatalf("decision %q returned %v", action, got)
		}
	}
	if confirmations != len(decisions) {
		t.Fatalf("forwarded %d decisions, want %d", confirmations, len(decisions))
	}
	for _, tc := range []struct {
		name   string
		header http.Header
		status int
	}{
		{"missing_origin", http.Header{}, 403},
		{"cross_origin", http.Header{"Origin": {"https://external.example"}}, 403},
		{"different_loopback_host", http.Header{"Origin": {"http://localhost:8787"}}, 403},
		{"different_port", http.Header{"Origin": {"http://127.0.0.1:9999"}}, 403},
		{"empty_origin", http.Header{"Origin": {""}}, 403},
		{"cross_site_fetch", http.Header{"Origin": {"http://" + host}, "Sec-Fetch-Site": {"cross-site"}}, 403},
		{"non_json", http.Header{"Origin": {"http://" + host}, "Content-Type": {"text/plain"}}, 400},
		{"observer_cookie", http.Header{"Origin": {"http://" + host}, "Cookie": {observerCookie + "=sample"}}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request("POST", approvalPath, host, loopback, tc.header, decision, tc.status)
		})
	}
	request("POST", approvalPath, host, loopback, sameOrigin, nil, 400)
	decision["binding_hash"] = "incorrect"
	request("POST", approvalPath, host, loopback, sameOrigin, decision, 403)
	decision["binding_hash"] = binding
	approved := request("POST", approvalPath, host, loopback, sameOrigin, decision, 200)
	replayed := request("POST", approvalPath, host, loopback, sameOrigin, decision, 200)
	if wirejson.Str(approved, "state") != "approved" || !wirejson.Same(approved, replayed) {
		t.Fatal(approved, replayed)
	}
	decision["decision"] = "reject"
	request("POST", approvalPath, host, loopback, sameOrigin, decision, 409)
}

func TestCollabL1WorkbenchRoleIsolation(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	task, _ := l.task()
	spawn := l.write(l.space+"/spawns", l.router, "isolation-spawn", Object{
		"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "review",
	}, 202)
	spawnID := wirejson.Str(spawn, "spawn_id")
	spawnPath := l.space + "/spawns/" + spawnID
	original := l.call("GET", spawnPath, l.router, nil, 200)
	item := l.write(l.space+"/questions", l.worker, "isolation-question", Object{"text": "continue?"}, 202)
	counts := func() [3]int {
		t.Helper()
		var values [3]int
		if err := l.app.db.QueryRow("SELECT (SELECT count(*) FROM collab_task), (SELECT count(*) FROM collab_event), (SELECT count(*) FROM collab_request)").Scan(&values[0], &values[1], &values[2]); err != nil {
			t.Fatal(err)
		}
		return values
	}
	before := counts()
	for _, principal := range []struct{ name, token string }{
		{"router", l.router}, {"worker", l.worker}, {"daemon", "daemon-a"}, {"other-user", "user-b"},
	} {
		t.Run(principal.name, func(t *testing.T) {
			for _, path := range []string{l.space, l.space + "/log?after=0", l.space + "/workers", l.space + "/artifacts",
				l.space + "/tasks", l.space + "/tasks/" + wirejson.Str(task, "task_id"), spawnPath} {
				l.call("GET", "/workbench"+path, principal.token, nil, 403)
			}
			for _, path := range []string{"/workbench/spaces", "/workbench/approvals"} {
				if principal.name == "other-user" {
					items := wirejson.List(l.call("GET", path, principal.token, nil, 200), "items")
					if items == nil || len(items) != 0 {
						t.Fatal("collection exposed another owner's records")
					}
				} else {
					l.call("GET", path, principal.token, nil, 403)
				}
			}
			l.write("/workbench"+l.space+"/messages", principal.token, "isolation-message", Object{"text": "deny"}, 403)
			l.write("/workbench"+l.space+"/inbox/"+wirejson.Str(item, "work_id")+"/replies", principal.token, "isolation-reply", Object{"text": "deny"}, 403)
			l.write("/workbench/approvals/"+spawnID, principal.token, "isolation-approval",
				Object{"decision": "approve", "binding_hash": original["binding_hash"]}, 403)
		})
	}
	if counts() != before || !wirejson.Same(original, l.call("GET", spawnPath, l.router, nil, 200)) {
		t.Fatal("denied workbench calls changed business state")
	}
	for _, path := range []string{l.space, l.space + "/log", l.space + "/workers", l.space + "/artifacts", spawnPath} {
		l.call("GET", path, l.router, nil, 200)
	}
	l.call("GET", l.space, l.worker, nil, 200)
	l.call("GET", spawnPath, l.worker, nil, 200)
}

func TestCollabL1UserProjectionRedactsCredentials(t *testing.T) {
	l := newCollabL1(t)
	// Register overlapping bearer values to verify longest-match precedence.
	for _, bearer := range []string{"demo", "demo/token"} {
		l.config.collab[service.Digest([]byte(bearer))] = Object{"role": "user", "subject": "owner"}
	}
	l.setup()
	spaceID := strings.TrimPrefix(l.space, "/spaces/")
	digest := service.Digest([]byte("public checksum"))
	payload := "router=" + l.router + ", worker=" + l.worker +
		"; user-a. daemon-a; /tmp/user-a/log; /tmp/demo/token; https://host/demo/token; /tmp/normal/path; aUtHoRiZaTiOn: bEaReR unregistered.example; Bearer another-example; checksum=" + digest
	if err := l.app.transact(t.Context(), func(tx *sql.Tx) error {
		space, err := dal.CollabGet(tx, dal.Spaces, spaceID)
		if err != nil {
			return err
		}
		space["name"] = "goal " + payload
		return dal.CollabSave(tx, dal.Spaces, spaceID, space)
	}); err != nil {
		t.Fatal(err)
	}
	task := l.write(l.space+"/tasks", l.router, "redact-task", Object{
		"worker_id": l.workerID, "instruction": "instruction " + payload, "scope": l.scope,
	}, 202)
	taskID := wirejson.Str(task, "task_id")
	work := wirejson.List(l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200), "items")[0].(Object)
	claim := l.write("/claims", "daemon-a", "redact-claim", Object{"daemon_id": "daemon-a", "work_id": work["work_id"],
		"session_id": "terminal", "input_busy": false, "exclusive_turn": true}, 200)
	claimID := wirejson.Str(claim, "claim_id")
	evidence := Object{"task_id": taskID, "claim_id": claimID, "session_id": "terminal", "turn_id": "turn", "state": "succeeded"}
	l.write("/claims/"+claimID+"/events", "daemon-a", "redact-start", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
	worker := wirejson.Str(l.write("/tokens", "daemon-a", "redact-worker-token", Object{
		"role": "worker", "space_id": spaceID, "task_id": taskID, "claim_id": claimID, "session_id": "terminal",
		"cwd": "/workspace/project", "attach_proof_hash": service.Digest([]byte("proof")),
	}, 200), "token")
	taskPath := l.space + "/tasks/" + taskID
	l.write(taskPath+"/reports", worker, "redact-result", Object{"seq": 1, "kind": "result",
		"summary": "result " + payload + " " + worker, "evidence": evidence}, 200)
	l.write(l.space+"/decisions", l.router, "redact-decision", Object{"question": "question " + payload}, 202)
	spawnBody := Object{"role": "reviewer Bearer role-example", "cwd": "/workspace/project/daemon-a", "tool": "codex", "reason": "reason " + payload}
	spawn := l.write(l.space+"/spawns", l.router, "redact-spawn", spawnBody, 202)
	spawnID := wirejson.Str(spawn, "spawn_id")
	spawnPath := l.space + "/spawns/" + spawnID
	rawSpawn := l.call("GET", spawnPath, l.router, nil, 200)
	if rawSpawn["reason"] != spawnBody["reason"] || rawSpawn["cwd"] != spawnBody["cwd"] || rawSpawn["role"] != spawnBody["role"] {
		t.Fatal("role API changed the original spawn fields")
	}

	assertClean := func(label string, out Object, present ...string) {
		t.Helper()
		raw := string(wirejson.JSONBytes(out))
		for _, secret := range []string{l.router, l.worker, worker, "user-a", "daemon-a;", "demo/token", "unregistered.example", "another-example", "bearer ", "approval_ticket"} {
			if strings.Contains(strings.ToLower(raw), strings.ToLower(secret)) {
				t.Fatalf("%s exposed a credential", label)
			}
		}
		for _, value := range append(present, "[redacted]", digest) {
			if !strings.Contains(raw, value) {
				t.Fatalf("%s lost a public field or its redaction marker", label)
			}
		}
	}
	const wb = "/workbench"
	binding := wirejson.Str(rawSpawn, "binding_hash")
	pending := l.call("GET", wb+"/approvals", "user-a", nil, 200)
	detail := l.call("GET", wb+spawnPath, "user-a", nil, 200)
	for _, item := range []Object{wirejson.List(pending, "items")[0].(Object), detail} {
		if item["cwd"] != "/workspace/project/[redacted]" || item["role"] != "reviewer [redacted]" ||
			item["binding_hash"] != binding || item["spawn_id"] != spawnID {
			t.Fatal("incorrect redaction or changed binding fields in spawn projection")
		}
	}
	assertClean("pending approvals", pending, binding, spawnID, "reason ")
	assertClean("CLI pending approvals", l.call("GET", "/approvals", "user-a", nil, 200), binding, spawnID, "reason ")
	assertClean("spawn detail", detail, binding, spawnID, "reason ")
	approval := Object{"decision": "approve", "binding_hash": binding}
	assertClean("approval", l.write(wb+"/approvals/"+spawnID, "user-a", "redact-approve", approval, 200), binding, spawnID)
	assertClean("approval replay", l.write("/approvals/"+spawnID, "user-a", "redact-approve", approval, 200), binding, spawnID)
	l.write("/claims/"+claimID+"/events", "daemon-a", "redact-stop", Object{"seq": 2, "kind": "stopped", "evidence": evidence}, 200)
	l.write(l.space+"/finish", l.router, "redact-finish", Object{"summary": "finish " + payload}, 200)
	assertClean("space list", l.call("GET", wb+"/spaces", "user-a", nil, 200), spaceID, "goal ", "finish ", "/tmp/[redacted]/log", "/tmp/[redacted];", "https://host/[redacted];", "/tmp/normal/path")
	assertClean("space detail", l.call("GET", wb+l.space, "user-a", nil, 200), spaceID, taskID, "instruction ", "finish ")
	assertClean("task details", l.call("GET", wb+taskPath, "user-a", nil, 200), taskID, "result ", "instruction ")
	assertClean("event log", l.call("GET", wb+l.space+"/log?after=0", "user-a", nil, 200), taskID, "question ", "result ", "reason ", "instruction ")
}

func TestCollabColdStartPreservesTaskAndApprovals(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	task, _ := l.task()
	create := func(request string) (string, Object) {
		t.Helper()
		spawn := l.write(l.space+"/spawns", l.router, request, Object{
			"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "review",
		}, 202)
		id := wirejson.Str(spawn, "spawn_id")
		path := "/workbench" + l.space + "/spawns/" + id
		return id, l.call("GET", path, "user-a", nil, 200)
	}
	approvedID, draft := create("cold-approved")
	pendingID, pending := create("cold-pending")
	approved := l.write("/workbench/approvals/"+approvedID, "user-a", "cold-decision",
		Object{"decision": "approve", "binding_hash": draft["binding_hash"]}, 200)
	taskPath := "/workbench" + l.space + "/tasks/" + wirejson.Str(task, "task_id")
	before := l.call("GET", taskPath, "user-a", nil, 200)
	for range 2 {
		l.reopen()
		for id, want := range map[string]Object{pendingID: pending, approvedID: approved} {
			live := l.call("GET", "/workbench"+l.space+"/spawns/"+id, "user-a", nil, 200)
			if !wirejson.Same(live, want) {
				t.Fatal("approval identity, binding or decision changed during restart")
			}
		}
		if !wirejson.Same(l.call("GET", taskPath, "user-a", nil, 200), before) {
			t.Fatal("task changed during restart")
		}
		l.call("GET", taskPath, l.router, nil, 403)
		l.call("GET", taskPath, l.worker, nil, 403)
	}
	*l.now = l.now.Add(service.TokenTTL + time.Second)
	l.reopen()
	l.call("GET", l.space, l.worker, nil, 403)
	l.call("GET", l.space, l.router, nil, 403)
	l.call("GET", taskPath, "user-a", nil, 200)
	l.write("/workbench/approvals/"+pendingID, "user-a", "cold-expired",
		Object{"decision": "approve", "binding_hash": pending["binding_hash"]}, 410)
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

func TestCollabRestartRecoversRunningClaimsWithNewEpoch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy bool
	}{{"normal restart", false}, {"legacy Worker-driven revocation", true}} {
		t.Run(tc.name, func(t *testing.T) {
			l := newCollabL1(t)
			l.setup()
			task, work := l.task()
			taskID := wirejson.Str(task, "task_id")
			taskPath := l.space + "/tasks/" + taskID
			cl := l.write("/claims", "daemon-a", "restart-claim", Object{"daemon_id": "daemon-a", "work_id": work["work_id"],
				"session_id": "terminal", "input_busy": false, "exclusive_turn": true}, 200)
			claimID := wirejson.Str(cl, "claim_id")
			events := "/claims/" + claimID + "/events"
			evidence := Object{"task_id": taskID, "session_id": "terminal", "claim_id": claimID, "turn_id": "running-turn"}
			l.write(events, "daemon-a", "restart-start", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
			poll := "/daemons/daemon-a/work"
			oldEpoch := wirejson.Str(l.call("GET", poll, "daemon-a", nil, 200), "server_epoch")
			if tc.legacy {
				if _, err := l.app.db.Exec(`UPDATE collab_claim SET data=json_set(data,'$.state','unknown','$.rewake_required',json('true'),'$.router_epoch',1)
 WHERE id=?`, l.wakeClaim); err != nil {
					t.Fatal(err)
				}
			}
			l.reopen()
			page := l.call("GET", poll, "daemon-a", nil, 200)
			epoch := wirejson.Str(page, "server_epoch")
			if epoch == "" || epoch == oldEpoch || l.state() != "unknown" {
				t.Fatal("boot did not invalidate active state", page)
			}
			route := "/claims/" + l.wakeClaim + "/events"
			routerProof := Object{"claim_id": l.wakeClaim, "session_id": "router-session", "state": "running", "verified": true, "server_epoch": epoch}
			l.call("GET", l.space+"/workers", l.router, nil, 403)
			l.write(route, "daemon-a", "current-router-reconcile", Object{"seq": 2, "kind": "reconcile", "evidence": routerProof}, 200)
			fresh := wirejson.Str(l.write("/tokens", "daemon-a", "restart-router", Object{"role": "router",
				"space_id": strings.TrimPrefix(l.space, "/spaces/"), "claim_id": l.wakeClaim}, 200), "token")
			if fresh == l.router || l.state() != "unknown" {
				t.Fatal("Router did not recover independently of the Worker")
			}
			l.call("GET", l.space+"/inbox", fresh, nil, 200)
			evidence["state"], evidence["verified"], evidence["server_epoch"] = "running", true, oldEpoch
			l.write(events, "daemon-a", "stale-worker-reconcile", Object{"seq": 2, "kind": "reconcile", "evidence": evidence}, 200)
			if got := wirejson.Obj(l.call("GET", taskPath, "user-a", nil, 200), "task"); got["state"] != "unknown" {
				t.Fatal("stale proof changed execution state", got)
			}
			evidence["server_epoch"] = epoch
			l.write(events, "daemon-a", "current-worker-reconcile", Object{"seq": 3, "kind": "reconcile", "evidence": evidence}, 200)
			if l.state() != "running" {
				t.Fatal("Space did not recover after the Worker reconciliation")
			}
			l.call("GET", l.space+"/workers", fresh, nil, 200)
			l.call("GET", l.space, l.worker, nil, 403)
			l.write("/tokens", "daemon-a", "issue-worker", Object{
				"role": "worker", "space_id": strings.TrimPrefix(l.space, "/spaces/"), "session_id": "terminal",
				"cwd": "/workspace/project", "attach_proof_hash": service.Digest([]byte("proof")),
			}, 403)
			worker := l.resignWorker("restart-worker")
			if worker == l.worker {
				t.Fatal("worker credential was reused")
			}
			l.call("GET", l.space, worker, nil, 200)
			for _, entry := range wirejson.List(l.call("GET", poll, "daemon-a", nil, 200), "claims") {
				if entry.(Object)["state"] != "started" {
					t.Fatal("claim was not recovered", entry)
				}
			}
		})
	}
}

func TestCollabWorkerInboxRequiresRecipientAndEpoch(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	space := strings.TrimPrefix(l.space, "/spaces/")
	workerPath := l.space + "/workers/" + l.workerID
	legacy := []Object{
		{"work_id": "cooperative-reply", "kind": "reply", "cooperative_worker_id": l.workerID, "membership_epoch": 1},
		{"work_id": "controlled-task", "kind": "task", "task": Object{"worker_id": l.workerID}},
		{"work_id": "controlled-reply", "kind": "reply", "worker_id": l.workerID, "target_role": "worker"},
		{"work_id": "missing-epoch", "kind": "message", "inbox_worker_id": l.workerID},
	}
	for _, data := range legacy {
		work := wirejson.Str(data, "work_id")
		if _, err := l.app.db.Exec("INSERT INTO collab_event(space_id,stream,seq,kind,data) VALUES(?,?,1,?,?)",
			space, "notice:"+work, data["kind"], string(wirejson.JSONBytes(data))); err != nil {
			t.Fatal(err)
		}
		l.call("GET", workerPath+"/inbox/"+work, l.worker, nil, 403)
		l.write(workerPath+"/inbox/"+work+"/ack", l.worker, "ack-"+work, Object{}, 403)
	}
	message := l.write(workerPath+"/messages", l.router, "current-message", Object{"text": "New message"}, 202)
	inbox := l.call("GET", workerPath+"/inbox", l.worker, nil, 200)
	items := wirejson.List(inbox, "items")
	if len(items) != 1 || wirejson.Obj(items[0].(Object), "data")["work_id"] != message["work_id"] {
		t.Fatal(inbox)
	}
}

func TestCollabRouterInboxScopesMessagesAndAcknowledgements(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	path := l.space + "/inbox"
	workerPath := l.space + "/workers/" + l.workerID
	question := l.write(l.space+"/questions", l.worker, "question", Object{"text": "Worker question"}, 202)
	message := l.write(l.space+"/messages", "user-a", "message", Object{"text": "User message"}, 202)
	decision := l.write(l.space+"/decisions", l.router, "decision", Object{"question": "Continue?"}, 202)
	reply := l.write(path+"/"+wirejson.Str(decision, "work_id")+"/replies", "user-a", "decision-reply", Object{"text": "Yes"}, 202)
	private := l.write(workerPath+"/messages", l.router, "worker-message", Object{"text": "Worker only"}, 202)
	entries := l.call("GET", path, l.router, nil, 200)
	items := wirejson.List(entries, "items")
	wantIDs := []any{question["work_id"], message["message_id"], reply["reply_id"]}
	if len(items) != len(wantIDs) || entries["has_more"] != false {
		t.Fatal(entries)
	}
	for i, value := range items {
		if wirejson.Obj(value.(Object), "data")["work_id"] != wantIDs[i] {
			t.Fatal(items)
		}
	}
	after := wirejson.Num(items[0].(Object), "cursor")
	if next := l.call("GET", fmt.Sprintf("%s?after=%d", path, after), l.router, nil, 200); len(wirejson.List(next, "items")) != 2 {
		t.Fatal(next)
	}
	questionPath := path + "/" + wirejson.Str(question, "work_id")
	l.call("GET", path, l.worker, nil, 403)
	l.call("GET", path, "user-a", nil, 403)
	l.call("GET", "/spaces/other/inbox", l.router, nil, 403)
	l.call("GET", workerPath+"/inbox", l.router, nil, 403)
	l.call("GET", path+"/"+wirejson.Str(private, "work_id"), l.router, nil, 403)
	l.call("GET", workerPath+"/inbox/"+wirejson.Str(question, "work_id"), l.worker, nil, 403)
	for _, request := range []string{"ack", "ack", "another-ack"} {
		if ack := l.write(questionPath+"/ack", l.router, request, Object{}, 200); ack["state"] != "read" {
			t.Fatal(ack)
		}
	}
	l.write(path+"/"+wirejson.Str(private, "work_id")+"/ack", l.router, "ack", Object{}, 403)
	entry := wirejson.Obj(l.call("GET", questionPath, l.router, nil, 200), "data")
	if entry["read"] != true || entry["text"] != "Worker question" {
		t.Fatal(entry)
	}
}

func TestCollabWorkbenchDeliveryReceiptsRetainMessageAndReplyBindings(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	wb := "/workbench" + l.space
	msg := l.write(wb+"/messages", "user-a", "message-delivery", Object{"text": "message"}, 202)
	question := l.write(l.space+"/questions", l.worker, "worker-question-delivery", Object{"text": "please answer"}, 202)
	reply := l.write(wb+"/inbox/"+wirejson.Str(question, "work_id")+"/replies", "user-a", "reply-delivery", Object{"text": "answer"}, 202)
	work := l.call("GET", "/daemons/daemon-a/work", "daemon-a", nil, 200)
	targets := map[string]Object{}
	for _, row := range wirejson.List(work, "items") {
		item := row.(Object)
		targets[wirejson.Str(item, "work_id")] = item
	}
	if targets[wirejson.Str(msg, "message_id")]["target_role"] != "router" ||
		targets[wirejson.Str(reply, "reply_id")]["target_role"] != "worker" || targets[wirejson.Str(reply, "reply_id")]["worker_id"] != l.workerID {
		t.Fatal("incorrect work routing")
	}
	url := "/daemons/daemon-a/receipts"
	for _, record := range []Object{msg, reply} {
		key := wirejson.Str(record, "delivery_id")
		body := Object{"work_id": key, "delivery_state": "delivered", "receipt_id": "receipt-" + key, "session_id": "terminal"}
		if record["message_id"] != nil {
			body["session_id"], body["claim_id"] = "router-session", l.wakeClaim
		}
		l.write(url, "user-a", "user-cannot-issue", body, 403)
		l.write(url, "daemon-a", "record-"+key, body, 200)
		l.write(url, "daemon-a", "record-"+key, body, 200)
	}
	answer := l.write(l.space+"/messages/"+wirejson.Str(msg, "message_id")+"/replies", l.router, "router-answer", Object{"text": "done"}, 202)
	replyPath := l.space + "/messages/" + wirejson.Str(msg, "message_id") + "/replies"
	replay := l.write(replyPath, l.router, "router-answer", Object{"text": "done"}, 202)
	if replay["reply_id"] != answer["reply_id"] {
		t.Fatal("idempotent retry returned a new reply")
	}
	conflict := l.write(replyPath, l.router, "other-answer", Object{"text": "duplicate"}, 409)
	if conflict["code"] != "event_conflict" {
		t.Fatal(model.Conflict)
	}
	if answer["item_id"] != msg["message_id"] {
		t.Fatal(answer)
	}
	found := map[string]Object{}
	for _, row := range wirejson.List(l.call("GET", wb+"/log", "user-a", nil, 200), "items") {
		event := row.(Object)
		if event["kind"] == "delivery_receipt" {
			data := wirejson.Obj(event, "data")
			key := wirejson.Str(data, "delivery_id")
			if found[key] != nil {
				t.Fatal("duplicate receipt", key)
			}
			found[key] = data
		}
	}
	if len(found) != 2 || found[wirejson.Str(msg, "delivery_id")]["message_id"] != msg["message_id"] ||
		found[wirejson.Str(reply, "delivery_id")]["item_id"] != question["work_id"] {
		t.Fatal("missing associated receipt", found)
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

func TestCollabWorkbenchRedactsRegisteredLongSubpath(t *testing.T) {
	l := newCollabL1(t)
	const secret = "one/two/three/four/five/six/seven/eight/nine/ten/eleven"
	l.config.collab[service.Digest([]byte(secret))] = Object{"role": "user", "subject": "other"}
	l.setup()
	l.write(l.space+"/messages", "user-a", "long-subpath", Object{"text": "Open /tmp/" + secret + "/report.txt"}, 202)
	raw := string(wirejson.JSONBytes(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200)))
	if strings.Contains(raw, secret) || !strings.Contains(raw, "/tmp/[redacted]/report.txt") {
		t.Fatal("long bearer subpath was not fully redacted")
	}
}

func TestCollabWorkbenchRedactsCredentialPunctuationAndLongUnmatchedText(t *testing.T) {
	l := newCollabL1(t)
	for _, registration := range l.config.collab {
		registration["bearer_segments"] = json.Number("1")
	}
	for _, secret := range []string{"aa/bb/cc", "aa/bb/cc/dd"} {
		l.config.collab[service.Digest([]byte(secret))] = Object{
			"role": "user", "subject": "other",
			"bearer_segments": json.Number(fmt.Sprint(1 + strings.Count(secret, "/"))),
		}
	}
	l.setup()
	path := strings.Repeat("nonmatch/", 80) + "leaf.txt"
	text := path + ` 凭证 aa/bb/cc. (aa/bb/cc/dd,) ["aa/bb/cc!"] 'aa/bb/cc?'; aa/bb/cc:`
	want := path + ` 凭证 [redacted]. ([redacted],) ["[redacted]!"] '[redacted]?'; [redacted]:`
	l.write(l.space+"/messages", "user-a", "punctuated-path", Object{"text": text}, 202)
	raw := string(wirejson.JSONBytes(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200)))
	if !strings.Contains(raw, strings.Trim(string(wirejson.JSONBytes(want)), `"`)) {
		t.Fatal("projection lost punctuation, modified the unrelated path, or exposed a credential")
	}
}

func BenchmarkCollabRedactLongUnmatchedPath(b *testing.B) {
	registry := map[string]Object{service.Digest([]byte("aa/bb/cc")): {"role": "user"}}
	for _, count := range []int{64, 256, 1024} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			path := strings.Repeat("nonmatch/", count) + "leaf"
			b.ReportAllocs()
			for b.Loop() {
				if service.RedactBootstrapBearer(path, registry, []int{3}, false) != path {
					b.Fatal("unrelated path modified")
				}
			}
		})
	}
}

func TestCollabRecoveredResultReissuesReportOnlyCredentialAfterRestart(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	task, work := l.task()
	taskID := wirejson.Str(task, "task_id")
	path := l.space + "/tasks/" + taskID
	cl := l.write("/claims", "daemon-a", "recover-result-claim", Object{"daemon_id": "daemon-a", "work_id": work["work_id"],
		"session_id": "terminal", "input_busy": false, "exclusive_turn": true}, 200)
	claimID := wirejson.Str(cl, "claim_id")
	events := "/claims/" + claimID + "/events"
	evidence := Object{"task_id": taskID, "session_id": "terminal", "claim_id": claimID, "turn_id": "running-turn"}
	binding := Object{"role": "worker", "space_id": strings.TrimPrefix(l.space, "/spaces/"), "session_id": "terminal",
		"cwd": "/workspace/project", "task_id": taskID, "claim_id": claimID}
	l.write("/tokens", "daemon-a", "no-proof-no-prior-issuance", binding, 403)
	binding["attach_proof_hash"] = service.Digest([]byte("proof"))
	l.write("/tokens", "daemon-a", "issue-before-start", binding, 200)
	delete(binding, "attach_proof_hash")
	l.write(events, "daemon-a", "recover-result-start", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
	l.reopen()
	evidence["state"], evidence["verified"] = "succeeded", true
	l.write(events, "daemon-a", "recover-result-stop", Object{"seq": 2, "kind": "reconcile", "evidence": evidence}, 200)
	credential := wirejson.Str(l.write("/tokens", "daemon-a", "recover-result-token", binding, 200), "token")
	l.call("GET", path, credential, nil, 403)
	report := Object{"seq": 1, "kind": "result", "evidence": evidence, "summary": "Recovered summary"}
	l.write(path+"/reports", credential, "stable-recovered-result", report, 200)
	l.write(path+"/reports", credential, "stable-recovered-result", report, 200)
	got := l.call("GET", path, "user-a", nil, 200)
	if wirejson.Obj(got, "task")["result_received"] != true || wirejson.Obj(got, "task")["execution_stopped"] != true ||
		wirejson.Obj(got, "result")["summary"] != report["summary"] {
		t.Fatal(got)
	}
}

func TestCollabWorkbenchMemberNames(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	path := "/workbench" + l.space + "/workers"
	check := func(want string) {
		t.Helper()
		result := l.call("GET", path, "user-a", nil, 200)
		got := wirejson.List(result, "workers")[0].(Object)
		if got["worker_id"] != l.workerID || got["session_name"] != want || got["display_name"] != want ||
			wirejson.Has(got, "cwd") || wirejson.Has(got, "session_id") {
			t.Fatalf("unexpected member projection: %v", got)
		}
	}
	check("Codex · project")
	l.write(l.space+"/tasks", l.router, "named-task", Object{
		"worker_id": l.workerID, "instruction": "private task instructions", "title": "核对回执", "scope": l.scope,
	}, 202)
	check("核对回执")
	check("核对回执")

	attach := Object{"tool": "codex", "session_id": "terminal", "cwd": "/workspace/project", "attach_proof": "proof",
		"capabilities": Object{"bind_existing": true, "input_busy": true, "exclusive_turn": true}}
	for i, bad := range []string{l.worker, "Bearer private-key", "/Users/alice/Private", "authorization: bearer private-key", "user-a", "proof"} {
		attach["session_name"] = bad
		response := l.write(l.space+"/attachments", l.worker, fmt.Sprintf("bad-name-%d", i), attach, 201)
		if wirejson.Has(response, "session_name") {
			t.Fatal("unsafe name was persisted")
		}
		check("核对回执")
	}

	credential := l.write("/tokens", "daemon-a", "named-token", Object{
		"role": "worker", "space_id": strings.TrimPrefix(l.space, "/spaces/"), "session_id": "terminal",
		"cwd": "/workspace/project", "attach_proof_hash": service.Digest([]byte("proof")), "session_name": "审阅会话",
	}, 200)
	delete(attach, "session_name")
	l.write(l.space+"/attachments", wirejson.Str(credential, "token"), "name-from-token", attach, 201)
	check("审阅会话")
	attach["session_name"] = " Connie 主会话 "
	l.write(l.space+"/attachments", wirejson.Str(credential, "token"), "name-from-attach", attach, 201)
	check("Connie 主会话")
	attach["display_name"] = "我的受控成员"
	l.write(l.space+"/attachments", wirejson.Str(credential, "token"), "explicit-name", attach, 201)
	check("我的受控成员")
	delete(attach, "display_name")
	l.write(l.space+"/attachments", wirejson.Str(credential, "token"), "preserve-explicit-name", attach, 201)
	l.reopen()
	check("我的受控成员")
}

func TestCollabWorkbenchMemberNameFromSafeDirectory(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	credential := "private/path-secret"
	l.config.collab[service.Digest([]byte(credential))] = Object{"role": "user", "subject": "other", "bearer_segments": json.Number("2")}
	for _, tc := range []struct{ cwd, name string }{
		{"/Users/alice/Private/Connie", "Codex · Connie"},
		{`C:\Users\alice\Private\Connie`, "Codex · Connie"},
		{"/Users/alice/" + credential, "成员 #" + l.workerID[len(l.workerID)-6:]},
		{"/Users/alice/" + l.worker, "成员 #" + l.workerID[len(l.workerID)-6:]},
		{"/Users/alice/token=secret", "成员 #" + l.workerID[len(l.workerID)-6:]},
		{"/", "成员 #" + l.workerID[len(l.workerID)-6:]},
		{"", "成员 #" + l.workerID[len(l.workerID)-6:]},
	} {
		_, err := l.app.db.Exec("UPDATE collab_worker SET data=json_set(data,'$.cwd',?) WHERE id=?", tc.cwd, l.workerID)
		if err != nil {
			t.Fatal(err)
		}
		result := l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200)
		got := wirejson.List(result, "workers")[0].(Object)
		if got["session_name"] != tc.name || got["display_name"] != tc.name || wirejson.Has(got, "cwd") {
			t.Fatalf("unsafe or incorrect directory-derived label: %v", got)
		}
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

func TestCollabSpawnRequiresBackgroundCapability(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	_, _, item := l.approvedSpawn()
	const route = "/daemons/daemon-a/capabilities"
	caps := Object{"tools": []string{"codex"}, "visible_spawn": true, "orphan_reconcile": true}
	l.write(route, "daemon-a", "legacy-caps", Object{"capabilities": caps}, 200)
	claim := Object{"daemon_id": "daemon-a", "work_id": item["work_id"]}
	l.write("/claims", "daemon-a", "legacy-claim", claim, 409)

	caps["background_spawn"], caps["visible_spawn"] = true, false
	caps["orphan_reconcile"] = false
	l.write(route, "daemon-a", "no-reconcile-caps", Object{"capabilities": caps}, 200)
	l.write("/claims", "daemon-a", "no-reconcile-claim", claim, 409)

	caps["orphan_reconcile"] = true
	caps["unknown_capability"] = true
	l.write(route, "daemon-a", "unknown-caps", Object{"capabilities": caps}, 400)
	delete(caps, "unknown_capability")
	l.write(route, "daemon-a", "background-caps", Object{"capabilities": caps}, 200)
	l.write("/claims", "daemon-a", "background-claim", claim, 200)
}

func TestCollabL1CreateProject(t *testing.T) {
	l := newCollabL1(t)
	daemonA := l.config.collab[service.Digest([]byte("daemon-a"))]
	daemonPeer := l.config.collab[service.Digest([]byte("daemon-peer"))]
	daemonB := l.config.collab[service.Digest([]byte("daemon-b"))]
	daemonA["owner_id"], daemonPeer["owner_id"], daemonB["owner_id"] = "local-user", "local-user", "local-user"
	l.config.collab[service.Digest([]byte("user-a"))]["subject"] = "local-user"

	const host = "127.0.0.1:8787"
	body := Object{"request_id": "new-project", "name": "Project name"}
	post := func(origin, site, cookie, listener string, status int) Object {
		t.Helper()
		req := httptest.NewRequest("POST", "http://"+host+collabURL+"/workbench/spaces", bytes.NewReader(wirejson.JSONBytes(body)))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.Header.Set("Sec-Fetch-Site", site)
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		req = req.WithContext(space.WorkbenchListenerContext(req.Context(), &net.TCPAddr{IP: net.ParseIP(listener), Port: 8787}))
		w := httptest.NewRecorder()
		l.app.ServeHTTP(w, req)
		l.expect(w, status)
		out, err := dal.CollabObject(w.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const origin = "http://" + host
	post("", "", "", "127.0.0.1", 403)
	post("https://external.example", "", "", "127.0.0.1", 403)
	post(origin, "cross-site", "", "127.0.0.1", 403)
	post(origin, "", observerCookie+"=sample", "127.0.0.1", 403)
	post(origin, "", "", "0.0.0.0", 403)
	l.call("POST", "/spaces", "", body, 403)
	l.call("POST", "/workbench/spaces", "daemon-a", body, 403)
	if out := l.call("POST", "/spaces", "user-b", body, 409); wirejson.Str(out, "code") != "not_ready" {
		t.Fatal(out)
	}
	if out := post(origin, "", "", "127.0.0.1", 409); wirejson.Str(out, "code") != "not_ready" {
		t.Fatal(out)
	}

	daemonB["expires_at"] = json.Number(fmt.Sprint(l.now.UnixMilli()))
	daemonPeer["scope"] = Object{"directories": []any{"/workspace"}, "actions": []any{"edit"}}
	if out := post(origin, "", "", "127.0.0.1", 409); wirejson.Str(out, "code") != "not_ready" {
		t.Fatal(out)
	}
	daemonPeer["scope"] = Object{"actions": []any{"edit"}, "directories": []any{"/workspace/project"}}
	body["scope"] = l.scope
	post(origin, "", "", "127.0.0.1", 400)
	l.call("POST", "/spaces", "user-a", body, 400)
	delete(body, "scope")
	l.call("POST", "/spaces", "user-a", Object{"request_id": body["request_id"]}, 400)
	for _, prefix := range []string{"", "/workbench"} {
		if got := l.call("POST", prefix+"/spaces", "user-a", Object{"request_id": "old-field", "goal": "Legacy input"}, 400); got["code"] != "invalid_request" {
			t.Fatal(got)
		}
		if got := l.call("POST", prefix+"/spaces", "user-a", Object{"request_id": "bad-name", "name": "a/b"}, 400); got["code"] != "invalid_display_name" {
			t.Fatal(got)
		}
	}

	out := post(origin, "", "", "127.0.0.1", 201)
	spaceID := wirejson.Str(out, "space_id")
	if !wirejson.ID(spaceID) || !wirejson.Same(out, Object{"space_id": spaceID, "project_id": spaceID, "name": body["name"], "state": "ready"}) {
		t.Fatal(out)
	}
	l.reopen()
	for _, replay := range []Object{post(origin, "", "", "127.0.0.1", 201), l.call("POST", "/spaces", "user-a", body, 201)} {
		if !wirejson.Same(out, replay) {
			t.Fatal(replay)
		}
	}
	if got := wirejson.List(l.call("GET", "/spaces", "user-a", nil, 200), "items"); len(got) != 1 || !wirejson.Same(got[0], out) {
		t.Fatal(got)
	}
	l.call("GET", "/spaces/"+spaceID, "user-b", nil, 403)
	body["name"] = "Different project name"
	if conflict := post(origin, "", "", "127.0.0.1", 409); wirejson.Str(conflict, "code") != "conflict" {
		t.Fatal(model.Conflict)
	}

	if err := l.app.transact(t.Context(), func(tx *sql.Tx) error {
		space, err := dal.CollabGet(tx, dal.Spaces, spaceID)
		if err != nil {
			return err
		}
		if space["owner_id"] != "local-user" || space["initiator"] != "local-user" || space["daemon_id"] != "daemon-a" || !wirejson.Same(space["scope"], l.scope) {
			t.Error(space)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l.space = "/spaces/" + spaceID
	var introductions []string
	for _, entry := range wirejson.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items") {
		event := entry.(Object)
		if event["kind"] != "reply" {
			continue
		}
		data := wirejson.Obj(event, "data")
		if data["router_intro"] != true || !wirejson.ID(data["work_id"]) || wirejson.Has(data, "reply_id") || wirejson.Has(data, "delivery_id") {
			t.Fatalf("introduction is not a log-only Router reply: %v", event)
		}
		introductions = append(introductions, wirejson.Str(data, "text"))
	}
	want := []string{
		"嗨，我是这个项目的协调员。你告诉我想做成什么，我来帮你拆任务、安排分工，跟进进度和结果。遇到需要你拍板的事，我会来问你。\n\n咱们先从哪件事开始？",
	}
	if !slices.Equal(introductions, want) {
		t.Fatalf("unexpected Router introductions after create replay: %v", introductions)
	}
	l.caps()
	message := l.write("/workbench"+l.space+"/messages", "user-a", "hello", Object{"text": "hello Router"}, 202)
	if message["delivery_state"] != "queued" {
		t.Fatal(message)
	}
	work := wirejson.List(l.call("GET", "/daemons/daemon-a/work?after=0", "daemon-a", nil, 200), "items")
	if len(work) != 2 || work[0].(Object)["kind"] != "wake" || work[1].(Object)["work_id"] != message["message_id"] {
		t.Fatalf("want one wake followed by the message, got %v", work)
	}
	claim := l.write("/claims", "daemon-a", "claim-router", Object{"daemon_id": "daemon-a", "work_id": work[0].(Object)["work_id"]}, 200)
	claimID := wirejson.Str(claim, "claim_id")
	l.write("/claims/"+claimID+"/events", "daemon-a", "start-router", Object{
		"seq": 1, "kind": "started", "evidence": Object{"session_id": "router-session"},
	}, 200)
	token := wirejson.Str(l.write("/tokens", "daemon-a", "issue-router", Object{
		"role": "router", "space_id": spaceID, "claim_id": claimID,
	}, 200), "token")
	l.write(l.space+"/messages/"+wirejson.Str(message, "message_id")+"/replies", token, "router-reply", Object{"text": "hello user"}, 202)
	if members := wirejson.List(l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200), "workers"); len(members) != 0 {
		t.Fatalf("unexpected Workers: %v", members)
	}
}

func TestExistingUserProjectQueuesRouterOnFirstMessage(t *testing.T) {
	l := newCollabL1(t)
	l.space = "/spaces/old-user-project"
	if err := l.app.transact(t.Context(), func(tx *sql.Tx) error {
		return dal.CollabSave(tx, dal.Spaces, "old-user-project", Object{
			"space_id": "old-user-project", "name": "legacy goal", "scope": l.scope,
			"owner_id": "owner", "daemon_id": "daemon-a", "state": "awaiting_attach", "initiator": "owner",
		})
	}); err != nil {
		t.Fatal(err)
	}
	l.caps()
	for _, req := range []string{"first-message", "second-message"} {
		l.write("/workbench"+l.space+"/messages", "user-a", req, Object{"text": req}, 202)
	}
	work := wirejson.List(l.call("GET", "/daemons/daemon-a/work?after=0", "daemon-a", nil, 200), "items")
	if len(work) != 3 || work[0].(Object)["kind"] != "wake" ||
		work[1].(Object)["kind"] != "message" || work[2].(Object)["kind"] != "message" || l.state() != "ready" {
		t.Fatalf("want one wake before the two messages, got %v", work)
	}
}

func TestCollabL1WorkerCreateSpaceScope(t *testing.T) {
	l := newCollabL1(t)
	token := wirejson.Str(l.write("/tokens", "daemon-a", "issue-create", Object{
		"role": "worker", "session_id": "terminal", "create_request": "create", "cwd": "/workspace/project", "scope": l.scope,
	}, 200), "token")
	l.write("/workbench/spaces", token, "create", Object{"name": "worker project", "scope": l.scope}, 403)
	l.write("/spaces", token, "another-request", Object{"name": "worker project", "scope": l.scope}, 403)
	l.write("/spaces", token, "create", Object{"name": "worker project"}, 400)
	outside := Object{"directories": []any{"/workspace"}, "actions": []any{"edit"}}
	l.write("/spaces", token, "create", Object{"name": "worker project", "scope": outside}, 403)
	out := l.write("/spaces", token, "create", Object{"name": "worker project", "scope": l.scope}, 201)
	if out["initiator"] != service.WorkerSubject("daemon-a", "owner", "terminal", "") || out["owner_id"] != "owner" || out["daemon_id"] != "daemon-a" ||
		out["state"] != "awaiting_attach" || wirejson.Has(out, "project_id") || !wirejson.Same(out["scope"], l.scope) {
		t.Fatal(out)
	}
}

func TestCollabWorkbenchWorkerRenameAndDelete(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	path := l.space + "/workers"
	member := path + "/" + l.workerID
	workbench := "/workbench" + member
	for _, action := range []string{"rename", "delete"} {
		l.write(workbench+"/"+action, "user-b", "nonowner", Object{}, 403)
		l.write(member+"/"+action, l.router, "router", Object{}, 403)
		l.write(path+"/"+l.wakeClaim+"/"+action, "user-a", "router-target", Object{"session_name": "Router"}, 404)
	}

	for _, bad := range []any{nil, "", "?", "——", "()", "/private", strings.Repeat("字", 65), "user-a", l.worker} {
		if got := l.write(workbench+"/rename", "user-a", "rename", Object{"session_name": bad}, 400); got["code"] != "invalid_display_name" {
			t.Fatal(got)
		}
	}
	body := Object{"session_name": "  Cafe\u0301 · 审阅  "}
	renamed := l.write(workbench+"/rename", "user-a", "rename", body, 200)
	if renamed["worker_id"] != l.workerID || renamed["session_name"] != "Café · 审阅" || renamed["session_name"] != renamed["display_name"] ||
		wirejson.Has(renamed, "session_id") || wirejson.Has(renamed, "cwd") {
		t.Fatal(renamed)
	}
	if got := l.write(member+"/rename", "user-a", "rename", body, 200); !wirejson.Same(got, renamed) {
		t.Fatal(got)
	}
	l.write(member+"/rename", "user-a", "rename", Object{"session_name": "其他名称"}, 409)
	if got := l.call("GET", "/workbench"+path, "user-a", nil, 200); !wirejson.Same(wirejson.List(got, "workers")[0], renamed) {
		t.Fatal(got)
	}

	task, queued := l.task()
	want := Object{"worker_id": l.workerID, "deleted": true}
	for _, route := range []struct{ path, request string }{
		{workbench, "delete"}, {member, "delete"}, {member, "retry-delete"},
	} {
		if got := l.write(route.path+"/delete", "user-a", route.request, Object{}, 200); !wirejson.Same(got, want) {
			t.Fatal(got)
		}
	}
	if got := l.call("GET", "/workbench"+path, "user-a", nil, 200); len(wirejson.List(got, "workers")) != 0 {
		t.Fatal(got)
	}
	l.write(member+"/rename", "user-a", "rename-after-removal", body, 404)
	l.call("GET", l.space, l.worker, nil, 403)
	l.write("/claims", "daemon-a", "claim-after-removal", Object{
		"daemon_id": "daemon-a", "work_id": queued["work_id"], "session_id": "terminal",
		"input_busy": false, "exclusive_turn": true,
	}, 409)
	if got := l.call("GET", l.space+"/tasks/"+wirejson.Str(task, "task_id"), "user-a", nil, 200); wirejson.Obj(got, "task")["state"] != "cancelled" {
		t.Fatal(got)
	}

	work := l.call("GET", "/daemons/daemon-a/work", "daemon-a", nil, 200)
	var notifications []Object
	for _, raw := range wirejson.List(work, "items") {
		item := raw.(Object)
		if item["kind"] == model.WorkerRemovedNotice {
			notifications = append(notifications, item)
		}
		if item["work_id"] == queued["work_id"] {
			t.Fatal("revoked task remains queued")
		}
	}
	if len(notifications) != 1 {
		t.Fatal(work)
	}
	notice := notifications[0]
	if notice["worker_id"] != l.workerID || notice["delivery_state"] != "queued" || notice["target_role"] != "router" ||
		notice["notification_only"] != true || !strings.Contains(wirejson.Str(notice, "text"), "Café · 审阅") ||
		!strings.Contains(wirejson.Str(notice, "text"), l.workerID) {
		t.Fatal(notice)
	}
	l.write("/daemons/daemon-a/receipts", "daemon-a", "receipt-after-removal", Object{
		"work_id": notice["work_id"], "delivery_state": "delivered", "receipt_id": "host-receipt",
		"session_id": "router-session", "claim_id": l.wakeClaim,
	}, 200)
}

func TestCollabDeleteWorkerWaitsForClaimAndLaunch(t *testing.T) {
	for _, blocker := range []string{"claimed task", "unbound launch"} {
		t.Run(blocker, func(t *testing.T) {
			l := newCollabL1(t)
			l.setup()
			if blocker == "claimed task" {
				_, item := l.task()
				l.write("/claims", "daemon-a", "task-claim", Object{
					"daemon_id": "daemon-a", "work_id": item["work_id"], "session_id": "terminal",
					"input_busy": false, "exclusive_turn": true,
				}, 200)
			} else if err := l.app.transact(context.Background(), func(tx *sql.Tx) error {
				return dal.CollabSave(tx, dal.Spawns, "unbound", Object{
					"space_id": strings.TrimPrefix(l.space, "/spaces/"), "session_id": "terminal", "launch_state": "started",
				})
			}); err != nil {
				t.Fatal(err)
			}
			path := "/workbench" + l.space + "/workers"
			if got := l.write(path+"/"+l.workerID+"/delete", "user-a", "delete", Object{}, 409); got["code"] != "not_ready" {
				t.Fatal(got)
			}
			if got := l.call("GET", path, "user-a", nil, 200); len(wirejson.List(got, "workers")) != 1 {
				t.Fatal(got)
			}
			log := l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200)
			for _, raw := range wirejson.List(log, "items") {
				if raw.(Object)["kind"] == model.WorkerRemovedNotice {
					t.Fatal("failed removal wrote a notice")
				}
			}
		})
	}
}

func TestCollabWorkbenchWorkerSelfDetachRemainsVisible(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	path := l.space + "/workers"
	l.write(path+"/"+l.workerID+"/detach", l.worker, "detach", Object{}, 202)
	workers := wirejson.List(l.call("GET", "/workbench"+path, "user-a", nil, 200), "workers")
	if len(workers) != 1 || workers[0].(Object)["state"] != "detached" {
		t.Fatal(workers)
	}
}

func TestCollabOwnerRemovalRevokesCooperativeMembership(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	registration := Object{
		"session_id": "cs_" + strings.Repeat("a", 64), "cwd": "/workspace/project", "display_name": "Registered Name",
		"registration_hash": service.Digest([]byte("registration-proof")), "session_name": "Native Title",
	}
	path := l.space + "/cooperative-registrations"
	member := l.write(path, "daemon-a", "register", registration, 200)
	worker := l.space + "/workers/" + wirejson.Str(member, "worker_id")
	l.write(worker+"/rename", "user-a", "rename", Object{"session_name": "Owned Name"}, 200)
	if got := l.write(path, "daemon-a", "register-again", registration, 200); got["display_name"] != "Owned Name" {
		t.Fatal(got)
	}
	workers := wirejson.List(l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200), "workers")
	if !slices.ContainsFunc(workers, func(raw any) bool {
		w := raw.(Object)
		return w["worker_id"] == member["worker_id"] && w["session_name"] == "Owned Name"
	}) {
		t.Fatal(workers)
	}
	proof := Object{"registration_hash": registration["registration_hash"], "session_id": registration["session_id"]}
	proof["membership_epoch"] = member["membership_epoch"]
	role := Object{"role": "worker", "attach_mode": service.Cooperative, "space_id": strings.TrimPrefix(l.space, "/spaces/"),
		"session_id": proof["session_id"], "membership_epoch": proof["membership_epoch"], "registration_hash": proof["registration_hash"]}
	token := wirejson.Str(l.write("/tokens", "daemon-a", "membership-token", role, 200), "token")
	task := l.write(l.space+"/tasks", l.router, "cooperative-queued", Object{
		"worker_id": member["worker_id"], "instruction": "queued task", "scope": l.scope,
	}, 202)
	l.write(worker+"/delete", "user-a", "remove-worker", Object{}, 200)
	l.call("GET", worker+"/inbox", token, nil, 403)
	l.write("/tokens", "daemon-a", "token-after-removal", role, 403)
	status := l.write(l.space+"/cooperative-membership", "daemon-a", "confirm-removal", proof, 200)
	if status["state"] != "detached" || status["membership_epoch"] != member["membership_epoch"] {
		t.Fatal(status)
	}
	if got := l.call("GET", l.space+"/tasks/"+wirejson.Str(task, "task_id"), "user-a", nil, 200); wirejson.Obj(got, "task")["state"] != "cancelled" {
		t.Fatal(got)
	}
}

func TestCollabWorkbenchRouterRename(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	path := l.space + "/router/rename"
	workbench := "/workbench" + path
	before := wirejson.Obj(l.call("GET", "/workbench"+l.space, "user-a", nil, 200), "space")
	if wirejson.Has(before, "session_name") || wirejson.Has(before, "display_name") {
		t.Fatal(before)
	}
	l.write(workbench, "user-b", "nonowner", Object{"session_name": "Router"}, 403)
	l.write(path, l.router, "router", Object{"session_name": "Router"}, 403)
	for _, bad := range []any{nil, "", "()", "a/b", strings.Repeat("字", 65), "user-a"} {
		if got := l.write(workbench, "user-a", "rename", Object{"session_name": bad}, 400); got["code"] != "invalid_display_name" {
			t.Fatal(got)
		}
	}
	body := Object{"session_name": "  Cafe\u0301 · 协调  "}
	got := l.write(workbench, "user-a", "rename", body, 200)
	if got["session_name"] != "Café · 协调" || got["display_name"] != got["session_name"] ||
		got["name"] != before["name"] || got["state"] != before["state"] || got["project_id"] != before["project_id"] ||
		wirejson.Has(got, "daemon_id") || wirejson.Has(got, "owner_id") {
		t.Fatal(got)
	}
	l.write(path, "user-a", "rename", Object{"session_name": "其他名称"}, 409)
	l.reopen()
	if replay := l.write(path, "user-a", "rename", body, 200); !wirejson.Same(replay, got) {
		t.Fatal(replay)
	}
	for _, prefix := range []string{"", "/workbench"} {
		overview := l.call("GET", prefix+l.space, "user-a", nil, 200)
		space := wirejson.Obj(overview, "space")
		if space["session_name"] != got["session_name"] || space["display_name"] != got["display_name"] || space["name"] != got["name"] {
			t.Fatal(overview)
		}
		l.write(prefix+l.space+"/router/delete", "user-a", "no-delete", Object{}, 404)
	}
}

func TestWorkbenchConversationQuotes(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	space := l.space
	pmo := "/workbench" + space + "/messages"
	worker := space + "/workers/" + l.workerID
	workerMessages := "/workbench" + worker + "/messages"
	cursorFor := func(field string, id any) any {
		t.Helper()
		log := l.call("GET", "/workbench"+space+"/log", "user-a", nil, 200)
		for _, raw := range wirejson.List(log, "items") {
			entry := raw.(Object)
			if wirejson.Obj(entry, "data")[field] == id {
				return entry["cursor"]
			}
		}
		t.Fatalf("missing %s %v in conversation log", field, id)
		return nil
	}

	original := l.write(pmo, "user-a", "original", Object{"text": "Review the logs"}, 202)
	answer := l.write(space+"/messages/"+wirejson.Str(original, "message_id")+"/replies", l.router, "router-answer",
		Object{"text": "这里有两条记录。\n" + strings.Repeat("详", 260)}, 202)
	answerCursor := cursorFor("reply_id", answer["reply_id"])
	body := Object{"text": "Please explain the second one", "reply_to_cursor": answerCursor}
	followup := l.write(pmo, "user-a", "answer-followup", body, 202)
	if !wirejson.Same(followup, l.write(pmo, "user-a", "answer-followup", body, 202)) {
		t.Fatal("replay did not return the same quoted message")
	}
	quote := wirejson.Obj(followup, "reply_to")
	if quote["cursor"] != answerCursor || !strings.HasPrefix(wirejson.Str(quote, "text"), "这里有两条记录。 详") ||
		len([]rune(wirejson.Str(quote, "text"))) != 240 {
		t.Fatal("invalid persisted Router excerpt", quote)
	}
	routerItem := wirejson.Obj(l.call("GET", space+"/inbox/"+wirejson.Str(followup, "delivery_id"), l.router, nil, 200), "data")
	if !wirejson.Same(quote, wirejson.Obj(routerItem, "reply_to")) || routerItem["text"] != body["text"] {
		t.Fatal("Router inbox lost the quote or modified the reply body")
	}
	l.write(workerMessages, "user-a", "router-source", body, 409)
	l.write(pmo, "user-a", "unverified-excerpt", Object{"text": "reply", "reply_to": quote}, 400)

	direct := l.write(worker+"/messages", l.router, "worker-original", Object{"text": "Inspect this task"}, 202)
	workerCursor := cursorFor("work_id", direct["work_id"])
	workerReply := Object{"text": "Inspect the latest version", "reply_to_cursor": workerCursor}
	l.write(pmo, "user-a", "worker-source", workerReply, 409)
	other := l.write(space+"/cooperative-registrations", "daemon-a", "different-quote-target", Object{
		"session_id": "cs_other_quote", "cwd": "/workspace/project", "display_name": "Other quote target",
		"registration_hash": service.Digest([]byte("other-quote-proof")),
	}, 200)
	l.write("/workbench"+space+"/workers/"+wirejson.Str(other, "worker_id")+"/messages",
		"user-a", "cross-worker", workerReply, 409)
	sent := l.write(workerMessages, "user-a", "worker-followup", workerReply, 202)
	workerQuote := wirejson.Obj(sent, "reply_to")
	if workerQuote["cursor"] != workerCursor || workerQuote["text"] != "Inspect this task" {
		t.Fatal("wrong Worker quote", sent)
	}
	received := wirejson.Obj(l.call("GET", worker+"/inbox/"+wirejson.Str(sent, "work_id"), l.worker, nil, 200), "data")
	if !wirejson.Same(workerQuote, wirejson.Obj(received, "reply_to")) {
		t.Fatal("Worker inbox lost the quote")
	}

	var privateCursor any
	for _, raw := range wirejson.List(l.call("GET", space+"/inbox", l.router, nil, 200), "items") {
		entry := raw.(Object)
		data := wirejson.Obj(entry, "data")
		if data["source_work_id"] == sent["work_id"] {
			privateCursor = entry["cursor"]
			if !wirejson.Same(workerQuote, wirejson.Obj(data, "reply_to")) {
				t.Fatal("private Router notification lost the context")
			}
		}
	}
	if privateCursor == nil {
		t.Fatal("missing private Router notification")
	}
	l.write(pmo, "user-a", "private-source", Object{"text": "reply", "reply_to_cursor": privateCursor}, 409)
	quotes := map[any]Object{followup["message_id"]: quote, sent["work_id"]: workerQuote}
	for _, raw := range wirejson.List(l.call("GET", "/workbench"+space+"/log", "user-a", nil, 200), "items") {
		data := wirejson.Obj(raw.(Object), "data")
		for _, field := range []string{"message_id", "work_id"} {
			if expected := quotes[data[field]]; expected != nil {
				if !wirejson.Same(expected, wirejson.Obj(data, "reply_to")) {
					t.Fatal("Workbench log lost the quote")
				}
				delete(quotes, data[field])
			}
		}
	}
	if len(quotes) != 0 {
		t.Fatal("missing quoted Workbench messages")
	}

	task, work := l.task()
	taskID := wirejson.Str(task, "task_id")
	claim := l.write("/claims", "daemon-a", "quote-result-claim", Object{
		"daemon_id": "daemon-a", "work_id": work["work_id"], "session_id": "terminal", "input_busy": false, "exclusive_turn": true,
	}, 200)
	claimID := wirejson.Str(claim, "claim_id")
	evidence := Object{"task_id": taskID, "claim_id": claimID, "session_id": "terminal", "turn_id": "quote-turn"}
	l.write("/claims/"+claimID+"/events", "daemon-a", "quote-result-start", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
	taskToken := wirejson.Str(l.write("/tokens", "daemon-a", "quote-result-token", Object{
		"role": "worker", "session_id": "terminal", "space_id": strings.TrimPrefix(space, "/spaces/"), "task_id": taskID,
		"claim_id": claimID, "cwd": "/workspace/project", "attach_proof_hash": service.Digest([]byte("proof")),
	}, 200), "token")
	evidence["state"] = "succeeded"
	const summary = "Worker result to quote"
	l.write(space+"/tasks/"+taskID+"/reports", taskToken, "quote-result-report",
		Object{"seq": 1, "kind": "result", "summary": summary, "artifact_ids": []string{}, "evidence": evidence}, 200)
	resultReply := l.write(workerMessages, "user-a", "quote-result-reply",
		Object{"text": "Review this result again", "reply_to_cursor": cursorFor("summary", summary)}, 202)
	if wirejson.Str(wirejson.Obj(resultReply, "reply_to"), "text") != summary {
		t.Fatal("task result could not be quoted in its Worker conversation")
	}

	if _, err := l.app.db.Exec(`INSERT INTO collab_space(id,data)
		SELECT 'other-quote-space', json_set(data,'$.space_id','other-quote-space') FROM collab_space WHERE id=?`,
		strings.TrimPrefix(space, "/spaces/")); err != nil {
		t.Fatal(err)
	}
	l.write("/workbench/spaces/other-quote-space/messages", "user-a", "cross-space-source", body, 409)
}

func TestWorkbenchDirectWorkerMessages(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	spaceID := strings.TrimPrefix(l.space, "/spaces/")
	controlled := l.space + "/workers/" + l.workerID
	register := l.write(l.space+"/cooperative-registrations", "daemon-a", "register-direct-target", Object{
		"session_id": "cs_direct", "cwd": "/workspace/project", "display_name": "Direct target",
		"registration_hash": service.Digest([]byte("direct-proof")),
	}, 200)
	cooperativeID := wirejson.Str(register, "worker_id")
	cooperative := l.space + "/workers/" + cooperativeID
	token := wirejson.Str(l.write("/tokens", "daemon-a", "issue-direct-target", Object{
		"role": "worker", "attach_mode": "cooperative", "space_id": spaceID, "session_id": "cs_direct",
		"membership_epoch": register["membership_epoch"], "registration_hash": service.Digest([]byte("direct-proof")),
	}, 200), "token")
	if _, err := l.app.db.Exec(`INSERT INTO collab_space(id,data)
		SELECT 'different-space', json_set(data,'$.space_id','different-space') FROM collab_space WHERE id=?`, spaceID); err != nil {
		t.Fatal(err)
	}

	path := "/workbench" + controlled + "/messages"
	message := "Check this credential: Bearer " + l.worker
	body := Object{"text": message}
	l.write(path, "user-b", "non-owner", Object{"text": "denied"}, 403)
	l.write(path, l.router, "wrong-role", Object{"text": "denied"}, 403)
	l.write(controlled+"/messages", "user-a", "old-route", Object{"text": "denied"}, 403)
	l.write("/workbench/spaces/different-space/workers/"+l.workerID+"/messages",
		"user-a", "cross-space", Object{"text": "denied"}, 403)
	l.write("/workbench"+l.space+"/workers/absent/messages", "user-a", "missing-worker", Object{"text": "denied"}, 403)
	l.write(path, "user-a", "fake-sender", Object{"text": "denied", "sender_role": "router"}, 400)
	crossOrigin := httptest.NewRequest("POST", "http://127.0.0.1"+collabURL+path,
		bytes.NewReader(wirejson.JSONBytes(Object{"request_id": "cross-origin", "text": "denied"})))
	crossOrigin.Header.Set("Origin", "http://localhost")
	crossOrigin.Header.Set("Content-Type", "application/json")
	crossOrigin.Header.Set("Authorization", "Bearer user-a")
	recorder := httptest.NewRecorder()
	l.app.ServeHTTP(recorder, crossOrigin)
	l.expect(recorder, 403)
	for _, workerPath := range []string{controlled, cooperative} {
		l.write("/workbench"+workerPath+"/messages", "user-a", "too-large",
			Object{"text": strings.Repeat("x", service.MaxCooperativeInboxItem)}, 413)
	}
	if overview := l.call("GET", "/workbench"+l.space, "user-a", nil, 200); overview["router_activity_state"] != "offline" {
		t.Fatal(overview)
	}
	if _, err := l.app.db.Exec(`CREATE TRIGGER fail_direct_notice BEFORE INSERT ON collab_event
		WHEN NEW.kind='worker_message_notice' BEGIN SELECT RAISE(ABORT, 'injected notice failure'); END`); err != nil {
		t.Fatal(err)
	}
	l.write(path, "user-a", "direct", body, 503)
	if _, err := l.app.db.Exec("DROP TRIGGER fail_direct_notice"); err != nil {
		t.Fatal(err)
	}
	if items := wirejson.List(l.call("GET", controlled+"/inbox", l.worker, nil, 200), "items"); len(items) != 0 {
		t.Fatal("Worker message was committed without the Router notice")
	}

	a := l.write(path, "user-a", "direct", body, 202)
	if !wirejson.Same(a, l.write(path, "user-a", "direct", body, 202)) {
		t.Fatal("retry changed the accepted message")
	}
	l.write(path, "user-a", "direct", Object{"text": "different"}, 409)
	b := l.write("/workbench"+cooperative+"/messages", "user-a", "direct", body, 202)
	if a["work_id"] == b["work_id"] || !wirejson.Has(a, "delivery_id") || wirejson.Has(b, "delivery_id") {
		t.Fatal(a, b)
	}

	want := map[any]Object{}
	for _, target := range []struct {
		msg             Object
		path, token, id string
	}{
		{a, controlled, l.worker, l.workerID},
		{b, cooperative, token, cooperativeID},
	} {
		item := target.msg
		if item["worker_id"] != target.id || item["space_id"] != spaceID || item["sender_role"] != "user" ||
			item["kind"] != "message" || item["delivery_state"] != "queued" || strings.Contains(wirejson.Str(item, "text"), l.worker) {
			t.Fatal("unexpected user response")
		}
		want[item["work_id"]] = item
		itemPath := target.path + "/inbox/" + wirejson.Str(item, "work_id")
		detail := wirejson.Obj(l.call("GET", itemPath, target.token, nil, 200), "data")
		if detail["sender_role"] != "user" || detail["text"] != message || detail["inbox_worker_id"] != target.id ||
			wirejson.Num(detail, "membership_epoch") < 1 {
			t.Fatal("unexpected worker inbox detail")
		}
		l.write(itemPath+"/ack", target.token, "read", Object{}, 200)
	}

	notices := map[any]bool{}
	for _, raw := range wirejson.List(l.call("GET", l.space+"/inbox", l.router, nil, 200), "items") {
		entry := raw.(Object)
		data := wirejson.Obj(entry, "data")
		source := data["source_work_id"]
		if entry["kind"] != "worker_message_notice" || notices[source] || want[source] == nil ||
			data["text"] != message || data["worker_id"] != want[source]["worker_id"] ||
			data["sender_role"] != "user" || data["sender_id"] != "owner" ||
			data["notification_only"] != true || data["router_only"] != true {
			t.Fatal("unexpected Router inbox notification")
		}
		notices[source] = true
		path := l.space + "/inbox/" + wirejson.Str(data, "work_id")
		l.call("GET", path, l.router, nil, 200)
		l.write(path+"/ack", l.router, "read-notice", Object{}, 200)
		l.write(l.space+"/messages/"+wirejson.Str(data, "work_id")+"/replies", l.router, "no-auto-reply", Object{"text": "denied"}, 404)
	}
	if len(notices) != 2 {
		t.Fatalf("expected two Router notifications, got %d", len(notices))
	}
	count := 0
	for _, raw := range wirejson.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items") {
		entry := raw.(Object)
		data := wirejson.Obj(entry, "data")
		if entry["kind"] == "worker_message_notice" || wirejson.Has(data, "source_work_id") || wirejson.Has(data, "sender_id") {
			t.Fatal("Router inbox data leaked to the workbench")
		}
		if want[data["work_id"]] == nil {
			continue
		}
		count++
		if data["sender_role"] != "user" || data["delivery_state"] != "read" || strings.Contains(wirejson.Str(data, "text"), l.worker) {
			t.Fatal("unexpected workbench projection")
		}
		for _, key := range []string{"cwd", "session_id", "thread_id", "inbox_worker_id", "target_role"} {
			if wirejson.Has(data, key) {
				t.Fatalf("unexpected public field %s", key)
			}
		}
	}
	if count != 2 {
		t.Fatalf("expected two workbench messages, got %d", count)
	}

	// Verify that detaching and detached members can no longer receive new sends.
	l.write(cooperative+"/detach", token, "leave", Object{}, 202)
	l.write("/workbench"+cooperative+"/messages", "user-a", "after-leave", Object{"text": "denied"}, 409)
	l.write(controlled+"/detach", l.worker, "leave", Object{}, 202)
	l.write(path, "user-a", "during-leave", Object{"text": "denied"}, 409)
	if _, err := l.app.db.Exec(`UPDATE collab_space SET data=json_set(data,'$.state','finished') WHERE id=?`, spaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := l.app.db.Exec(`UPDATE collab_worker SET data=json_set(data,'$.state','attached') WHERE id=?`, l.workerID); err != nil {
		t.Fatal(err)
	}
	l.write(path, "user-a", "after-finish", Object{"text": "denied"}, 409)
}

func TestWorkerCommandApprovalNoticeUsesPrivateRouterInbox(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	task, work := l.task()
	claim := l.write("/claims", "daemon-a", "claim-worker-command-task", Object{
		"daemon_id": "daemon-a", "work_id": work["work_id"], "session_id": "terminal",
		"input_busy": false, "exclusive_turn": true,
	}, 200)
	path := l.space + "/worker-command-approvals"
	body := Object{"approval_id": "approval-a", "task_id": task["task_id"], "claim_id": claim["claim_id"],
		"worker_id": l.workerID, "session_id": "terminal"}
	l.write(path, l.router, "approval-a", body, 403)
	body["session_id"] = "other-session"
	l.write(path, "daemon-a", "approval-a", body, 403)
	body["session_id"] = "terminal"
	check := maps.Clone(body)
	check["approval_id"], check["membership_epoch"] = "check-worker-approval", 2
	l.write(path, "daemon-a", "check-worker-approval", check, 409)
	check["membership_epoch"] = 1
	validated := l.write(path, "daemon-a", "check-worker-approval", check, 202)
	if len(validated) != 1 || validated["approval_id"] != "check-worker-approval" {
		t.Fatal(validated)
	}
	routerInbox := l.call("GET", l.space+"/inbox", l.router, nil, 200)
	if strings.Contains(string(wirejson.JSONBytes(routerInbox)), "check-worker-approval") {
		t.Fatal("session approval validation sent a Router notification")
	}
	notice := l.write(path, "daemon-a", "approval-a", body, 202)
	if notice["router_only"] != true || notice["notification_only"] != true || notice["approval_id"] != "approval-a" {
		t.Fatal(notice)
	}
	replay := l.write(path, "daemon-a", "approval-a", body, 202)
	if replay["work_id"] != notice["work_id"] {
		t.Fatal("replayed notice was duplicated")
	}
	id := wirejson.Str(notice, "work_id")
	inbox := l.space + "/inbox/" + id
	item := wirejson.Obj(l.call("GET", inbox, l.router, nil, 200), "data")
	if item["task_id"] != task["task_id"] || item["approval_id"] != "approval-a" {
		t.Fatal(item)
	}
	l.call("GET", inbox, "user-a", nil, 403)
	l.call("GET", l.space+"/workers/"+l.workerID+"/inbox/"+id, l.worker, nil, 403)
	userLog := l.call("GET", l.space+"/log", "user-a", nil, 200)
	if strings.Contains(string(wirejson.JSONBytes(userLog)), id) {
		t.Fatal("private Worker review appeared in user log")
	}
}

func TestCollabProjectRename(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	l.write(l.space+"/router/rename", "user-a", "set-router-name", Object{"session_name": "协调员"}, 200)
	path := l.space + "/rename"
	workbench := "/workbench" + path
	l.write(workbench, "user-b", "nonowner", Object{"name": "Other project"}, 403)
	l.write(path, l.router, "router", Object{"name": "Other project"}, 403)
	l.write("/spaces/missing-project/rename", "user-a", "missing", Object{"name": "Other project"}, 404)
	l.write("/workbench/spaces/missing-project/rename", "user-a", "missing", Object{"name": "Other project"}, 404)

	for _, body := range []Object{{}, {"name": nil}, {"name": ""}, {"name": 42}, {"goal": "Old field"}, {"name": "Project", "scope": l.scope}} {
		if got := l.write(workbench, "user-a", "bad-shape", body, 400); got["code"] != "invalid_request" {
			t.Fatal(got)
		}
	}
	for _, bad := range []string{"  ", "()", "a/b", strings.Repeat("字", 65), "user-a"} {
		if got := l.write(path, "user-a", "bad-name", Object{"name": bad}, 400); got["code"] != "invalid_display_name" {
			t.Fatal(got)
		}
	}

	assertProject := func(got Object) {
		t.Helper()
		if got["name"] != "Café · 项目" || got["project_id"] != strings.TrimPrefix(l.space, "/spaces/") ||
			got["session_name"] != "协调员" || got["display_name"] != "协调员" ||
			wirejson.Has(got, "goal") || wirejson.Has(got, "daemon_id") || wirejson.Has(got, "owner_id") {
			t.Fatal(got)
		}
	}
	body := Object{"name": "  Cafe\u0301 · 项目  "}
	got := l.write(workbench, "user-a", "rename", body, 200)
	assertProject(got)
	l.write(path, "user-a", "rename", Object{"name": "其他项目"}, 409)
	l.reopen()
	if replay := l.write(path, "user-a", "rename", body, 200); !wirejson.Same(replay, got) {
		t.Fatal(replay)
	}
	for _, prefix := range []string{"", "/workbench"} {
		assertProject(wirejson.Obj(l.call("GET", prefix+l.space, "user-a", nil, 200), "space"))
		items := wirejson.List(l.call("GET", prefix+"/spaces", "user-a", nil, 200), "items")
		if len(items) != 1 {
			t.Fatal(items)
		}
		assertProject(items[0].(Object))
	}
}

func TestCollabLegacyProjectName(t *testing.T) {
	l := newCollabL1(t)
	const id = "legacy-project"
	if err := l.app.transact(t.Context(), func(tx *sql.Tx) error {
		// Insert the old shape directly, bypassing the current record writer.
		_, err := tx.Exec("INSERT INTO collab_space(id,data) VALUES(?,?)", id, wirejson.JSONBytes(Object{
			"space_id": id, "goal": "旧项目名称", "scope": l.scope,
			"owner_id": "owner", "daemon_id": "daemon-a", "state": "ready", "initiator": "owner",
		}))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"", "/workbench"} {
		detail := wirejson.Obj(l.call("GET", prefix+"/spaces/"+id, "user-a", nil, 200), "space")
		items := wirejson.List(l.call("GET", prefix+"/spaces", "user-a", nil, 200), "items")
		if len(items) != 1 {
			t.Fatal(items)
		}
		for _, got := range []Object{detail, items[0].(Object)} {
			if got["name"] != "旧项目名称" || wirejson.Has(got, "goal") {
				t.Fatal(got)
			}
		}
	}
	l.write("/spaces/"+id+"/rename", "user-a", "rename-old", Object{"name": "新项目名称"}, 200)
	if err := l.app.transact(t.Context(), func(tx *sql.Tx) error {
		var raw []byte
		if err := tx.QueryRow("SELECT data FROM collab_space WHERE id=?", id).Scan(&raw); err != nil {
			return err
		}
		record, err := dal.CollabObject(raw)
		if err == nil && (record["name"] != "新项目名称" || wirejson.Has(record, "goal")) {
			t.Fatal(record)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCollabLegacyCreateReplay(t *testing.T) {
	for _, test := range []struct {
		role, field string
	}{
		{"user", "name"},
		{"user", "goal"},
		{"worker", "name"},
		{"worker", "goal"},
	} {
		t.Run(test.field+"/"+test.role, func(t *testing.T) {
			l := newCollabL1(t)
			const requestID = "legacy-create"
			const projectName = "Project name"
			const secret = "secret/token"
			l.config.collab[service.Digest([]byte(secret))] = Object{"role": "user", "subject": "other"}
			l.config.collab[service.Digest([]byte("daemon-b"))]["expires_at"] = json.Number(fmt.Sprint(l.now.UnixMilli()))

			bearer := "user-a"
			paths := []string{"/spaces", "/workbench/spaces"}
			current := Object{"request_id": requestID, "name": projectName}
			legacy := Object{"request_id": requestID, "goal": projectName}
			if test.role == "worker" {
				paths = paths[:1]
				bearer = wirejson.Str(l.write("/tokens", "daemon-a", "issue-legacy-create", Object{
					"role": "worker", "session_id": "terminal", "create_request": requestID,
					"cwd": "/workspace/project", "scope": l.scope,
				}, 200), "token")
				current["scope"], legacy["scope"] = l.scope, l.scope
			}
			for _, path := range paths {
				if got := l.call("POST", path, bearer, legacy, 400); got["code"] != "invalid_request" {
					t.Fatal(got)
				}
			}
			want := l.call("POST", "/spaces", bearer, current, 201)
			want["name"] = projectName + " /[redacted]"
			if err := l.app.transact(t.Context(), func(tx *sql.Tx) error {
				var raw []byte
				const operation = `["spaces",{}]`
				if err := tx.QueryRow("SELECT response FROM collab_request WHERE operation=? AND request_id=?", operation, requestID).Scan(&raw); err != nil {
					return err
				}
				cached, err := dal.CollabObject(raw)
				if err != nil {
					return err
				}
				delete(cached, "name")
				cached["goal"] = projectName + " /" + secret
				_, err = tx.Exec("UPDATE collab_request SET hash=?, response=? WHERE operation=? AND request_id=?",
					service.Digest(wirejson.JSONBytes(legacy)), wirejson.JSONBytes(cached), operation, requestID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			first, second := current, legacy
			if test.field == "goal" {
				first, second = legacy, current
			}
			for _, replay := range []Object{first, second} {
				for _, path := range paths {
					if got := l.call("POST", path, bearer, replay, 201); !wirejson.Same(got, want) {
						t.Fatalf("%s replay for %v = %v, want %v", path, replay, got, want)
					}
				}
			}
			current["name"] = "Different name"
			for _, path := range paths {
				if got := l.call("POST", path, bearer, current, 409); got["code"] != "conflict" {
					t.Fatal(got)
				}
			}
		})
	}
}

func TestCollabRestartMigratesLegacyProjectNames(t *testing.T) {
	l := newCollabL1(t)
	states := []string{"running", "waiting_user"}
	if err := l.app.transact(t.Context(), func(tx *sql.Tx) error {
		for _, state := range states {
			record := Object{"space_id": state, "goal": "Legacy name", "state": state}
			if _, err := tx.Exec("INSERT INTO collab_space(id,data) VALUES(?,?)", state, wirejson.JSONBytes(record)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l.reopen()
	if err := l.app.transact(t.Context(), func(tx *sql.Tx) error {
		for _, state := range states {
			var raw []byte
			if err := tx.QueryRow("SELECT data FROM collab_space WHERE id=?", state).Scan(&raw); err != nil {
				return err
			}
			record, err := dal.CollabObject(raw)
			if err != nil {
				return err
			}
			want := Object{"space_id": state, "name": "Legacy name", "state": "unknown"}
			if !wirejson.Same(record, want) {
				return fmt.Errorf("stored %s record = %v, want %v", state, record, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCollabMessageImages(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jX1cAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	send := func(path, bearer, metadata string, code int, images ...[]byte) Object {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.WriteField("message", metadata); err != nil {
			t.Fatal(err)
		}
		for _, image := range images {
			part, err := writer.CreateFormFile("images", "../../private.png")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write(image); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		res := l.request(http.MethodPost, collabURL+path, bearer, writer.FormDataContentType(), body.Bytes())
		l.expect(res, code)
		out, err := dal.CollabObject(res.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	path := l.space + "/messages"
	const metadata = `{"request_id":"image-message"}`
	message := send("/workbench"+path, "user-a", metadata, 202, png)
	var key string
	if err := l.app.db.QueryRow("SELECT storage_key FROM collab_message_attachment").Scan(&key); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, "attachment-") || filepath.Base(key) != key {
		t.Fatalf("invalid key %q", key)
	}
	if err := l.app.db.QueryRow("SELECT bytes FROM collab_message_attachment").Scan(new([]byte)); err == nil {
		t.Fatal("legacy bytes column is present")
	}
	imagePath := filepath.Join(l.messageAttachments, key)
	info, err := os.Stat(imagePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0400 {
		t.Fatalf("image file permissions = %o", info.Mode().Perm())
	}
	assertOnlyImage := func() {
		t.Helper()
		entries, err := os.ReadDir(l.messageAttachments)
		if err != nil || len(entries) != 1 || entries[0].Name() != key {
			t.Fatalf("unexpected staged files %v: %v", entries, err)
		}
	}
	assertOnlyImage()
	if replay := send(path, "user-a", metadata, 202, png); !wirejson.Same(replay, message) {
		t.Fatal("retry changed message or image IDs")
	}
	assertOnlyImage()
	image := wirejson.List(message, "images")[0].(Object)
	if wirejson.Str(message, "text") != "" || wirejson.Str(image, "media_type") != "image/png" ||
		wirejson.Num(image, "size") != int64(len(png)) || wirejson.Str(image, "hash") != service.Digest(png) || len(image) != 4 {
		t.Fatalf("unexpected metadata: %v", message)
	}
	updatedPNG := append(bytes.Clone(png), 0)
	send(path, "user-a", metadata, 409, updatedPNG)
	assertOnlyImage()

	// Fail after image rows were inserted, once before COMMIT and once at COMMIT.
	if _, err := l.app.db.Exec(`
CREATE TABLE test_image_parent (id INTEGER PRIMARY KEY);
CREATE TABLE test_image_child (id INTEGER REFERENCES test_image_parent(id) DEFERRABLE INITIALLY DEFERRED);
CREATE TRIGGER fail_image_request BEFORE INSERT ON collab_request
WHEN NEW.request_id = 'image-rollback'
BEGIN SELECT RAISE(ABORT, 'test rollback'); END;
CREATE TRIGGER fail_image_commit BEFORE INSERT ON collab_request
WHEN NEW.request_id = 'image-commit-failure'
BEGIN INSERT INTO test_image_child VALUES (1); END;`); err != nil {
		t.Fatal(err)
	}
	for _, requestID := range []string{"image-rollback", "image-commit-failure"} {
		send(path, "user-a", fmt.Sprintf(`{"request_id":%q}`, requestID), 503, png, png)
		assertOnlyImage()
	}
	send(path, "user-a", `{"request_id":"invalid-image","text":"caption"}`, 400, []byte("<svg></svg>"))
	send(path, "user-a", `{"request_id":"count"}`, 413, png, png, png, png, png)
	large := make([]byte, 4<<20)
	copy(large, png)
	send(path, "user-a", `{"request_id":"size"}`, 413, append(bytes.Clone(large), 0))
	send(path, "user-a", `{"request_id":"total"}`, 413, large, large, png)
	send(path+"/missing/replies", l.router, `{"request_id":"multipart-reply","text":"answer"}`, 400, png)
	send(l.space+"/inbox/missing/replies", "user-a", `{"request_id":"user-reply","text":"answer"}`, 400, png)
	l.write(path, "user-a", "empty", Object{"text": ""}, 400)

	suffix := "/" + wirejson.Str(message, "message_id") + "/images/" + wirejson.Str(image, "image_id")
	for _, tc := range []struct{ path, token string }{
		{path + suffix, "user-a"}, {path + suffix, "daemon-a"}, {"/workbench" + path + suffix, "user-a"},
	} {
		got := l.request("GET", collabURL+tc.path, tc.token, "", nil)
		l.expect(got, 200)
		if got.Header().Get("Content-Type") != "image/png" || !bytes.Equal(got.Body.Bytes(), png) ||
			got.Header().Get("X-Content-Type-Options") != "nosniff" || got.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Fatalf("incorrect binary response: %v", got.Header())
		}
	}
	l.expect(l.request("GET", collabURL+"/workbench"+path+suffix, "daemon-a", "", nil), 403)
	for _, token := range []string{"user-b", "daemon-b", l.router, ""} {
		l.expect(l.request("GET", collabURL+path+suffix, token, "", nil), 403)
	}
	l.expect(l.request("GET", collabURL+path+strings.Replace(suffix, wirejson.Str(message, "message_id"), "different-message", 1), "user-a", "", nil), 404)
	log := l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200)
	var found bool
	for _, value := range wirejson.List(log, "items") {
		data := wirejson.Obj(value.(Object), "data")
		if wirejson.Str(data, "message_id") == wirejson.Str(message, "message_id") {
			found = wirejson.Same(data["images"], message["images"])
		}
	}
	if !found {
		t.Fatal("message image metadata missing from log")
	}
	var rows int
	if err := l.app.db.QueryRow("SELECT count(*) FROM collab_message_attachment").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("unexpected stored image count %d: %v", rows, err)
	}
	if err := os.Remove(imagePath); err != nil {
		t.Fatal(err)
	}
	l.expect(l.request("GET", collabURL+path+suffix, "user-a", "", nil), 503)
	for _, damaged := range [][]byte{updatedPNG, bytes.Repeat([]byte{'x'}, len(png))} {
		if err := os.WriteFile(imagePath, damaged, 0600); err != nil {
			t.Fatal(err)
		}
		l.expect(l.request("GET", collabURL+path+suffix, "user-a", "", nil), 503)
	}
}

func TestUserMessageWorkerMentions(t *testing.T) {
	l := newCollabL1(t)
	l.setupSpace("-other")
	foreign := l.workerID
	l.setup()
	spaceID := strings.TrimPrefix(l.space, "/spaces/")
	register := func(session string) (Object, string) {
		hash := service.Digest([]byte("proof-" + session))
		member := l.write(l.space+"/cooperative-registrations", "daemon-a", "register-"+session, Object{
			"session_id": session, "cwd": "/workspace/project", "display_name": session, "registration_hash": hash,
		}, 200)
		token := l.write("/tokens", "daemon-a", "issue-"+session, Object{
			"role": "worker", "attach_mode": "cooperative", "space_id": spaceID, "session_id": session,
			"membership_epoch": member["membership_epoch"], "registration_hash": hash,
		}, 200)
		return member, wirejson.Str(token, "token")
	}
	target, targetToken := register("cs_target")
	other, otherToken := register("cs_other")
	targetID := wirejson.Str(target, "worker_id")
	targetInbox := l.space + "/workers/" + targetID + "/inbox"
	otherInbox := l.space + "/workers/" + wirejson.Str(other, "worker_id") + "/inbox"
	controlledInbox := l.space + "/workers/" + l.workerID + "/inbox"

	for _, invalid := range []string{"missing-worker", foreign, "router-session", "owner"} {
		rejected := l.write(l.space+"/messages", "user-a", "mention-"+invalid, Object{
			"text": "must not be written", "mentions": []Object{{"worker_id": targetID}, {"worker_id": invalid}},
		}, 400)
		if rejected["code"] != "invalid_request" {
			t.Fatal(rejected)
		}
	}
	body := Object{"text": "请 @目标 和 @终端 看看", "mentions": []Object{
		{"worker_id": targetID}, {"worker_id": l.workerID}, {"worker_id": targetID},
	}}
	path := "/workbench" + l.space + "/messages"
	accepted := l.write(path, "user-a", "mention-request", body, 202)
	if !wirejson.Same(accepted, l.write(path, "user-a", "mention-request", body, 202)) {
		t.Fatal("mention replay changed the response")
	}
	wantMentions := []any{Object{"worker_id": targetID}, Object{"worker_id": l.workerID}}
	if !wirejson.Same(accepted["mentions"], wantMentions) {
		t.Fatal(accepted)
	}
	messageID := wirejson.Str(accepted, "message_id")
	routerCopy := wirejson.Obj(l.call("GET", l.space+"/inbox/"+messageID, l.router, nil, 200), "data")
	if routerCopy["target_role"] != "router" || !wirejson.Same(routerCopy["mentions"], wantMentions) {
		t.Fatal(routerCopy)
	}
	for _, recipient := range []struct {
		path, token, id string
		epoch           any
	}{
		{targetInbox, targetToken, targetID, target["membership_epoch"]},
		{controlledInbox, l.worker, l.workerID, json.Number("1")},
	} {
		page := l.call("GET", recipient.path, recipient.token, nil, 200)
		items := wirejson.List(page, "items")
		if len(items) != 1 {
			t.Fatal(page)
		}
		copy := wirejson.Obj(items[0].(Object), "data")
		if copy["mention_message_id"] != messageID || copy["text"] != body["text"] ||
			copy["inbox_worker_id"] != recipient.id || copy["membership_epoch"] != recipient.epoch ||
			copy["sender_role"] != "user" || wirejson.Has(copy, "mentions") {
			t.Fatal(copy)
		}
		workID := wirejson.Str(copy, "work_id")
		l.call("GET", recipient.path+"/"+workID, recipient.token, nil, 200)
		l.call("GET", otherInbox+"/"+workID, otherToken, nil, 403)
		l.call("GET", l.space+"/inbox/"+workID, l.router, nil, 403)
		l.call("GET", recipient.path+"/"+messageID, recipient.token, nil, 403)
	}
	if page := l.call("GET", otherInbox, otherToken, nil, 200); len(wirejson.List(page, "items")) != 0 {
		t.Fatal(page)
	}
	for _, token := range []string{"user-a", l.router} {
		log := l.call("GET", l.space+"/log", token, nil, 200)
		var count int
		for _, item := range wirejson.List(log, "items") {
			entry := wirejson.Obj(item.(Object), "data")
			if entry["text"] == "must not be written" {
				t.Fatal(entry)
			}
			if entry["text"] == body["text"] {
				count++
				if entry["message_id"] != messageID || !wirejson.Same(entry["mentions"], wantMentions) {
					t.Fatal(entry)
				}
			}
		}
		if count != 1 {
			t.Fatal(log)
		}
	}
	l.call("GET", l.space+"/log", targetToken, nil, 403)
}
