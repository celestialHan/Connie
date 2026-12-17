package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/handler/space"
	"connie/internal/server/model"
	"connie/internal/server/service"
)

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
	l.app.workbenchRouterApproval = func(ctx context.Context, space string, body Object) (Object, int) {
		if body["action"] == "enable_spawn" {
			if space != strings.TrimPrefix(l.space, "/spaces/") || body["id"] != space {
				t.Fatal(body)
			}
		} else if body["action"] != "spawn" && body["action"] != "spawn_remember" || body["id"] != spawn["spawn_id"] {
			t.Fatal(body)
		}
		if body["proof"] == nil {
			return Object{"code": "passkey_required"}, 428
		}
		return Object{"state": "verified"}, 200
	}
	var logs bytes.Buffer
	l.app.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	assertAudit := func(status int, level, result, reason string) {
		t.Helper()
		requireLog(t, &logs, Object{"event": "collab.request", "level": level, "result": result,
			"reason": reason, "http_status": float64(status)})
		forbidLog(t, &logs, strings.Repeat("f", 32), "private-challenge", "private-proof")
		logs.Reset()
	}
	request("POST", approvalPath, host, loopback, sameOrigin, decision, 428)
	assertAudit(428, "WARN", "challenge", "passkey_required")
	allowed := l.app.workbenchRouterApproval
	l.app.workbenchRouterApproval = func(ctx context.Context, space string, body Object) (Object, int) {
		return Object{"code": "passkey_invalid"}, 403
	}
	decision["proof"] = Object{"challenge": "private-challenge", "credential": Object{"id": "private-proof"}}
	request("POST", approvalPath, host, loopback, sameOrigin, decision, 403)
	assertAudit(403, "WARN", "rejected", "outside_scope")
	delete(decision, "proof")
	l.app.workbenchRouterApproval = allowed
	request("POST", "/approvals/"+wirejson.Str(spawn, "spawn_id"), host, loopback, http.Header{"Authorization": {"Bearer user-a"}}, decision, 403)
	request("POST", "/workbench"+l.space+"/spawn-auto-approval/enable", host, loopback, sameOrigin, Object{"request_id": "auto"}, 428)
	decision["auto_approve_spawn"] = true
	request("POST", approvalPath, host, loopback, sameOrigin, decision, 428)
	delete(decision, "auto_approve_spawn")
	decision["proof"] = Object{"challenge": "test", "credential": Object{}}
	decision["binding_hash"] = "incorrect"
	request("POST", approvalPath, host, loopback, sameOrigin, decision, 403)
	decision["binding_hash"] = binding
	approved := request("POST", approvalPath, host, loopback, sameOrigin, decision, 200)
	replayed := request("POST", approvalPath, host, loopback, sameOrigin, decision, 200)
	if wirejson.Str(approved, "state") != "approved" || !wirejson.Same(approved, replayed) {
		t.Fatal(approved, replayed)
	}
	delete(decision, "proof")
	decision["decision"] = "reject"
	request("POST", approvalPath, host, loopback, sameOrigin, decision, 409)

	sessionKey := strings.Repeat("f", 64)
	l.app.workbenchLogin = func(ctx context.Context, session string, req WorkbenchRequest) (Object, int) {
		action := req.Action
		return Object{"authenticated": action == "status" && session == sessionKey}, 200
	}
	logs.Reset()
	request("GET", "/workbench/approvals", host, loopback, http.Header{}, nil, 401)
	assertAudit(401, "WARN", "rejected", "unauthorized")
	request("POST", approvalPath, host, loopback, sameOrigin, decision, 401)
	signed := sameOrigin.Clone()
	signed.Set(loginHeader, sessionKey)
	request("GET", "/workbench/approvals", host, loopback, signed, nil, 401)
	signed.Set(loginHeader, sessionKey[:32])
	request("GET", "/workbench/approvals", host, loopback, signed, nil, 401)
	signed.Set("Cookie", "connie_session_8787="+sessionKey[32:])
	login := l.app.workbenchLogin
	l.app.workbenchLogin = func(ctx context.Context, session string, req WorkbenchRequest) (Object, int) { return nil, 503 }
	request("GET", "/workbench/approvals", host, loopback, signed, nil, 503)
	assertAudit(503, "ERROR", "failed", "unavailable")
	l.app.workbenchLogin = login
	request("GET", "/workbench/approvals", host, loopback, signed, nil, 200)
	l.app.workbenchRouterApproval = func(ctx context.Context, space string, body Object) (Object, int) {
		if wirejson.Str(wirejson.Obj(body, "proof"), "session") != sessionKey {
			t.Fatal("missing authenticated session")
		}
		return Object{"state": "verified"}, 200
	}
	request("POST", "/workbench"+l.space+"/spawn-auto-approval/enable", host, loopback, signed, Object{"request_id": "login-enable"}, 200)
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

func TestManagedApprovalMigration(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	other := *l
	other.setupSpace("-other")
	spawn := func(project *collabL1, tag string) string {
		t.Helper()
		project.write(project.space+"/spawn-auto-approval/enable", "user-a", "enable-"+tag, Object{}, 200)
		created := project.write(project.space+"/spawns", project.router, tag, Object{
			"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": tag,
		}, 202)
		if created["state"] != "approved" {
			t.Fatal(created)
		}
		return wirejson.Str(created, "spawn_id")
	}
	legacy := spawn(l, "legacy")
	verified := spawn(&other, "verified")
	err := l.app.transact(t.Context(), func(tx *sql.Tx) error {
		for table, id := range map[string]string{"collab_space": strings.TrimPrefix(other.space, "/spaces/"), "collab_spawn": verified} {
			if _, err := tx.Exec("UPDATE "+table+" SET data=json_set(data,'$.spawn_verified',json('true')) WHERE id=?", id); err != nil {
				return err
			}
		}
		if err := dal.RetireUnverifiedGrants(tx); err != nil {
			return err
		}
		return dal.RetireUnverifiedGrants(tx)
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(project *collabL1, id string, enabled bool, state string) {
		t.Helper()
		detail := project.call("GET", project.space, "user-a", nil, 200)
		view := project.call("GET", project.space+"/spawns/"+id, "user-a", nil, 200)
		if wirejson.Obj(detail, "space")["auto_approve_spawn"] != enabled || view["state"] != state {
			t.Fatalf("wanted auto=%t, state=%s", enabled, state)
		}
	}
	check(l, legacy, false, "expired")
	check(&other, verified, true, "approved")
}

func TestWorkbenchLoginCookie(t *testing.T) {
	const host = "localhost:8788"
	secret := strings.Repeat("a", 32) + strings.Repeat("b", 32)
	s := &Server{workbenchLogin: func(ctx context.Context, session string, req WorkbenchRequest) (Object, int) {
		action := req.Action
		if action == "finish" {
			return Object{"session": secret}, 200
		}
		return Object{"authenticated": session == secret && action != "logout"}, 200
	}}
	call := func(action, header string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://"+host+"/workbench/session", strings.NewReader(`{"action":"`+action+`"}`))
		req = req.WithContext(space.WorkbenchListenerContext(req.Context(), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}))
		req.Header.Set("Origin", "http://"+host)
		req.Header.Set("Content-Type", "application/json")
		if header != "" {
			req.Header.Set(loginHeader, header)
		}
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.login(w, req)
		if w.Code != 200 {
			t.Fatalf("%s: %d", action, w.Code)
		}
		return w
	}
	result := call("finish", "")
	var body struct{ Session string }
	if json.Unmarshal(result.Body.Bytes(), &body) != nil || body.Session != secret[:32] || strings.Contains(result.Body.String(), secret[32:]) {
		t.Fatal("invalid session split")
	}
	cookie := result.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge != 2592000 || cookie.Path != "/" || cookie.Value != secret[32:] {
		t.Fatal("invalid cookie")
	}
	for _, w := range []*httptest.ResponseRecorder{
		call("renew", "", cookie), call("renew", body.Session), call("renew", body.Session, cookie, cookie),
		call("renew", body.Session, &http.Cookie{Name: "connie_session_8787", Value: cookie.Value}),
	} {
		if w.Header().Get("Set-Cookie") != "" || !strings.Contains(w.Body.String(), `"authenticated":false`) {
			t.Fatal("invalid renewal")
		}
	}
	if call("status", body.Session, cookie).Header().Get("Set-Cookie") != "" {
		t.Fatal("polling renewed cookie")
	}
	if call("renew", body.Session, cookie).Result().Cookies()[0].MaxAge != 2592000 {
		t.Fatal("renewal failed")
	}
	if call("logout", body.Session, cookie).Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("logout failed")
	}
}
