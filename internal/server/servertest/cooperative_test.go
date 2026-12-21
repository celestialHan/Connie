package servertest

import (
	"strings"
	"testing"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

func TestCooperativeMembershipLifecycle(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	space := strings.TrimPrefix(l.space, "/spaces/")
	register := func(session, nonce, secret, cwd string, status int) Object {
		return l.write(l.space+"/cooperative-registrations", "daemon-a", nonce, Object{
			"session_id": session, "cwd": cwd, "display_name": "项目 · " + session, "registration_hash": rules.Digest([]byte(secret)),
		}, status)
	}
	a := register("cs_a", "register-a", "secret-a", "/workspace/project", 200)
	b := register("cs_b", "register-b", "secret-b", "/workspace/project", 200)
	outside := register("cs_out", "register-out", "secret-out", "/another/project", 200)
	const legacyEligibility = "execution_eligible"
	if a["worker_id"] == b["worker_id"] || a["router_state"] != "available" || jsonx.Has(outside, legacyEligibility) ||
		jsonx.Obj(a, "capabilities")["exclusive_turn"] != false || jsonx.Has(a, "registration_hash") {
		t.Fatal(a, b, outside)
	}
	if !protocol.EqualJSON(a, register("cs_a", "register-a", "secret-a", "/workspace/project", 200)) {
		t.Fatal("registration replay changed")
	}
	register("cs_a", "register-a", "secret-a", "/another/project", 409)
	l.write(l.space+"/cooperative-registrations", "user-a", "user-register", Object{}, 403)
	l.write(l.space+"/cooperative-registrations", "daemon-a", "fake-proof", Object{
		"session_id": "cs_forged", "cwd": "/workspace/project", "display_name": "Worker", "registration_hash": rules.Digest([]byte("secret")),
		"attach_proof": "fake", "exclusive": true,
	}, 400)
	fields := func(session, secret string, epoch any) Object {
		return Object{"space_id": space, "session_id": session, "registration_hash": rules.Digest([]byte(secret)), "membership_epoch": epoch}
	}
	issue := func(session, secret, nonce string, epoch any, task, claim string, status int) string {
		body := fields(session, secret, epoch)
		body["role"], body["attach_mode"] = "worker", coordination.Cooperative
		if task != "" {
			body["task_id"], body["claim_id"] = task, claim
		}
		return jsonx.Str(l.write("/tokens", "daemon-a", nonce, body, status), "token")
	}
	peer := fields("cs_a", "secret-a", a["membership_epoch"])
	peer["role"], peer["attach_mode"] = "worker", coordination.Cooperative
	l.write("/tokens", "daemon-peer", "peer-forged", peer, 403)
	token := issue("cs_a", "secret-a", "member-a", a["membership_epoch"], "", "", 200)
	tokenB := issue("cs_b", "secret-b", "member-b", b["membership_epoch"], "", "", 200)
	worker := l.space + "/workers/" + jsonx.Str(a, "worker_id")
	l.write("/tokens", token, "no-issue", Object{}, 403)
	l.write(l.space+"/attachments", token, "no-attachment", Object{}, 403)
	l.call("GET", worker+"/inbox", tokenB, nil, 403)
	// Memberships created before the upgrade may still carry the old hint.
	if _, err := l.storage.Exec(`UPDATE collab_worker SET data=json_set(data,'$.execution_eligible',json('false')) WHERE id=?`, outside["worker_id"]); err != nil {
		t.Fatal(err)
	}
	l.write(l.space+"/tasks", l.router, "outside-task-scope", Object{
		"worker_id": outside["worker_id"], "instruction": "scope", "scope": Object{
			"directories": []string{"/another/project"}, "actions": []string{"edit"},
		},
	}, 403)
	l.write(l.space+"/tasks", l.router, "outside-worker-cwd", Object{"worker_id": outside["worker_id"], "instruction": "scope", "scope": l.scope}, 202)
	dispatch := func(request string) Object {
		return l.write(l.space+"/tasks", l.router, request, Object{"worker_id": a["worker_id"], "instruction": "work", "scope": l.scope}, 202)
	}
	l.write(l.space+"/decisions", l.router, "waiting-user", Object{"question": "Review this decision?"}, 202)
	if l.state() != "waiting_user" {
		t.Fatal(l.state())
	}
	task := dispatch("self-task")
	tid := jsonx.Str(task, "task_id")
	taskPath := l.space + "/tasks/" + tid
	if task["delivery_state"] != "waiting_for_claim" {
		t.Fatal(task)
	}
	inbox := l.call("GET", worker+"/inbox", token, nil, 200)
	items := jsonx.List(inbox, "items")
	if len(items) != 1 {
		t.Fatal(inbox)
	}
	item := jsonx.Obj(items[0].(Object), "data")
	l.write("/claims", "daemon-a", "no-controlled-claim", Object{"daemon_id": "daemon-a", "work_id": item["work_id"]}, 409)
	l.write(taskPath+"/steer", l.router, "no-steer", Object{"instruction": "stop"}, 409)
	for _, raw := range jsonx.List(l.call("GET", "/daemons/daemon-a/work", "daemon-a", nil, 200), "items") {
		if raw.(Object)["work_id"] == item["work_id"] {
			t.Fatal("cooperative task entered daemon queue")
		}
	}
	l.write(worker+"/claims", token, "early-claim", Object{"task_id": tid}, 409)
	l.write(l.space+"/cooperative-registrations", "daemon-a", "bad-name", Object{"session_id": "cs_cam",
		"cwd": "/workspace/project", "display_name": "bad\u202eName", "registration_hash": rules.Digest([]byte("name"))}, 400)
	prepare := fields("cs_a", "secret-a", a["membership_epoch"])
	delete(prepare, "space_id")
	prepare["cwd"] = "/workspace/project"
	l.write(taskPath+"/cooperative-prepare", "daemon-a", "approve-cwd", prepare, 200)
	claim := l.write(worker+"/claims", token, "self-claim", Object{"task_id": tid}, 200)
	if !protocol.EqualJSON(claim, l.write(worker+"/claims", token, "self-claim", Object{"task_id": tid}, 200)) || jsonx.Has(claim, "turn_id") {
		t.Fatal(claim)
	}
	if l.state() != "waiting_user" {
		t.Fatal(l.state())
	}
	taskToken := issue("cs_a", "secret-a", "task-token", a["membership_epoch"], tid, jsonx.Str(claim, "claim_id"), 200)
	l.call("GET", worker+"/inbox", taskToken, nil, 403)
	l.write(taskPath+"/reports", token, "no-member-report", Object{"seq": 1, "kind": "progress"}, 403)
	l.write(taskPath+"/reports", taskToken, "progress", Object{"seq": 1, "kind": "progress", "summary": "working"}, 200)
	question := l.legacyQuestion(jsonx.Str(a, "worker_id"), "Need a decision")
	answer := l.write(l.space+"/messages/"+jsonx.Str(question, "work_id")+"/replies", l.router, "answer", Object{"text": "Proceed"}, 202)
	page := l.call("GET", worker+"/inbox?after="+string(protocol.JSONBytes(inbox["cursor"])), token, nil, 200)
	if len(jsonx.List(page, "items")) != 1 || jsonx.Obj(jsonx.List(page, "items")[0].(Object), "data")["delivery_state"] != "queued" {
		t.Fatal(page)
	}
	l.write(worker+"/inbox/"+jsonx.Str(answer, "work_id")+"/ack", token, "ack", Object{}, 200)
	read := l.call("GET", worker+"/inbox?after="+string(protocol.JSONBytes(inbox["cursor"])), token, nil, 200)
	if jsonx.Obj(jsonx.List(read, "items")[0].(Object), "data")["delivery_state"] != "read" {
		t.Fatal(read)
	}
	other := l.call("GET", l.space+"/workers/"+jsonx.Str(b, "worker_id")+"/inbox", tokenB, nil, 200)
	if len(jsonx.List(other, "items")) != 0 {
		t.Fatal(other)
	}
	tooBig := l.write(l.space+"/router/messages", token, "oversize", Object{"text": strings.Repeat("x", coordination.MaxCooperativeInboxItem)}, 413)
	if tooBig["code"] != "too_large" {
		t.Fatal(tooBig)
	}
	// Older questions remain deliverable through the current workbench.
	question = l.legacyQuestion(jsonx.Str(a, "worker_id"), "Ask the user")
	reply := l.write("/workbench"+l.space+"/inbox/"+jsonx.Str(question, "work_id")+"/replies", "user-a", "user-reply", Object{"text": "Approved"}, 202)
	replyID := jsonx.Str(reply, "reply_id")
	userReply := jsonx.List(l.call("GET", worker+"/inbox", token, nil, 200), "items")
	replyCursor := jsonx.Num(userReply[len(userReply)-1].(Object), "cursor")
	notified := false
	for _, raw := range jsonx.List(l.call("GET", "/daemons/daemon-a/work", "daemon-a", nil, 200), "items") {
		w := raw.(Object)
		if w["kind"] == "cooperative_inbox" && w["inbox_worker_id"] == a["worker_id"] && jsonx.Num(w, "cursor") == replyCursor {
			notified = true
		}
	}
	if !notified {
		t.Fatal("user reply did not wake the cooperative inbox")
	}
	checkDelivery := func(path, bearer, want string) {
		t.Helper()
		response := l.call("GET", path, bearer, nil, 200)
		for _, entry := range jsonx.List(response, "items") {
			data := jsonx.Obj(entry.(Object), "data")
			if data["reply_id"] == replyID && data["delivery_state"] == want {
				return
			}
		}
		t.Fatalf("%s: expected reply %s with state %s, got %v", path, replyID, want, response)
	}
	log := "/workbench" + l.space + "/log"
	checkDelivery(worker+"/inbox", token, "queued")
	checkDelivery(log, "user-a", "queued")
	l.write(worker+"/inbox/"+replyID+"/ack", tokenB, "foreign-ack", Object{}, 403)
	checkDelivery(log, "user-a", "queued")
	l.write(worker+"/inbox/"+replyID+"/ack", token, "user-reply-ack", Object{}, 200)
	l.write(worker+"/inbox/"+replyID+"/ack", token, "user-reply-ack-repeated", Object{}, 200)
	checkDelivery(worker+"/inbox", token, "read")
	checkDelivery(log, "user-a", "read")
	oldMessage := l.write(l.space+"/workers/"+jsonx.Str(b, "worker_id")+"/messages", l.router, "before-reattach", Object{"text": "Only for the old binding"}, 202)
	staleQuestion := l.legacyQuestion(jsonx.Str(b, "worker_id"), "Is this still needed?")
	l.write(l.space+"/workers/"+jsonx.Str(b, "worker_id")+"/detach", tokenB, "detach-b", Object{}, 202)
	register("cs_b", "reattach-b", "new-secret-b", "/workspace/project", 200)
	for _, raw := range jsonx.List(l.call("GET", "/daemons/daemon-a/work", "daemon-a", nil, 200), "items") {
		w := raw.(Object)
		if w["work_id"] == oldMessage["work_id"] || w["kind"] == "cooperative_inbox" && w["inbox_worker_id"] == b["worker_id"] {
			t.Fatal("old membership notification leaked after reattach")
		}
	}
	staleReply := l.write(l.space+"/messages/"+jsonx.Str(staleQuestion, "work_id")+"/replies", l.router, "answer-old-membership", Object{"text": "No"}, 409)
	if staleReply["code"] != "not_ready" {
		t.Fatal(staleReply)
	}
	queued := dispatch("later-task")
	detach := l.write(worker+"/detach", token, "detach", Object{}, 202)
	if detach["state"] != "detaching" {
		t.Fatal(detach)
	}
	l.write(worker+"/claims", token, "late-claim", Object{"task_id": queued["task_id"]}, 409)
	l.reopen()
	var legacyStored bool
	if err := l.storage.QueryRow(`SELECT json_type(data,'$.execution_eligible') IS NOT NULL FROM collab_worker WHERE id=?`, outside["worker_id"]).Scan(&legacyStored); err != nil || legacyStored {
		t.Fatalf("stale eligibility after restart: present=%t err=%v", legacyStored, err)
	}
	l.call("GET", worker+"/inbox", token, nil, 200)
	evidence := Object{"source": "self_report", "work_finished": true, "state": "succeeded", "task_id": tid, "claim_id": claim["claim_id"], "session_id": "cs_a", "membership_epoch": a["membership_epoch"]}
	result := Object{"seq": 2, "kind": "result", "evidence": evidence, "summary": "done"}
	evidence["verified"] = true
	l.write(taskPath+"/reports", taskToken, "forged-report", result, 400)
	delete(evidence, "verified")
	ack := l.write(taskPath+"/reports", taskToken, "result", result, 200)
	if !protocol.EqualJSON(ack, l.write(taskPath+"/reports", taskToken, "result", result, 200)) {
		t.Fatal(ack)
	}
	result["summary"] = "different"
	l.write(taskPath+"/reports", taskToken, "conflicting-result", result, 409)
	view := jsonx.Obj(l.call("GET", "/workbench"+taskPath, "user-a", nil, 200), "task")
	if view["completion_basis"] != "self_report" || view["self_reported_finished"] != true || view["execution_stopped"] == true {
		t.Fatal(view)
	}
	workers := l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200)
	if strings.Contains(string(protocol.JSONBytes(workers)), "registration_hash") || !strings.Contains(string(protocol.JSONBytes(workers)), "项目 · cs_a") {
		t.Fatal(workers)
	}
	register("cs_a", "register-a", "secret-a", "/workspace/project", 403)
	register("cs_a", "reuse-secret", "secret-a", "/workspace/project", 403)
	again := register("cs_a", "reattach", "new-secret", "/workspace/project", 200)
	if jsonx.Num(again, "membership_epoch") != jsonx.Num(a, "membership_epoch")+1 {
		t.Fatal(again)
	}
	l.write(taskPath+"/reports", taskToken, "result", result, 403)
	issue("cs_a", "secret-a", "stale-secret", again["membership_epoch"], "", "", 403)
	issue("cs_a", "new-secret", "stale-task", again["membership_epoch"], tid, jsonx.Str(claim, "claim_id"), 403)
}

func TestCooperativeRegistrationNormalizesDisplayName(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	path := l.space + "/cooperative-registrations"
	body := Object{"session_id": "cs_nfc", "cwd": "/workspace/project", "display_name": "  Cafe\u0301 각  ", "registration_hash": rules.Digest([]byte("nfc"))}
	member := l.write(path, "daemon-a", "nfc", body, 200)
	if member["display_name"] != "Café 각" {
		t.Fatal(member)
	}
	body["display_name"] = "Café 각"
	if !protocol.EqualJSON(member, l.write(path, "daemon-a", "nfc", body, 200)) ||
		!protocol.EqualJSON(member, l.write(path, "daemon-a", "nfc-retry", body, 200)) {
		t.Fatal("canonically equivalent names changed the binding")
	}
	// Simulate a pre-normalization database that already accepted this request.
	body["request_id"], body["display_name"] = "nfc", "Cafe\u0301 각"
	legacy := make(Object, len(member))
	for key, val := range member {
		legacy[key] = val
	}
	legacy["display_name"] = body["display_name"]
	if _, err := l.storage.Exec("UPDATE collab_request SET hash=?,response=? WHERE request_id=?", rules.Digest(protocol.JSONBytes(body)), protocol.JSONBytes(legacy), "nfc"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.storage.Exec("UPDATE collab_worker SET data=json_set(data,'$.display_name',?) WHERE id=?", body["display_name"], member["worker_id"]); err != nil {
		t.Fatal(err)
	}
	body["display_name"] = "Café 각"
	if !protocol.EqualJSON(member, l.write(path, "daemon-a", "nfc", body, 200)) ||
		!protocol.EqualJSON(member, l.write(path, "daemon-a", "nfc-legacy-retry", body, 200)) {
		t.Fatal("legacy normalized name did not replay")
	}
}

func TestCooperativeWorkNotices(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	space := strings.TrimPrefix(l.space, "/spaces/")
	member := l.write(l.space+"/cooperative-registrations", "daemon-a", "register", Object{
		"session_id": "cs_notice", "cwd": "/workspace/project", "display_name": "Reviewer", "registration_hash": rules.Digest([]byte("proof")),
	}, 200)
	id := jsonx.Str(member, "worker_id")
	const work = "/daemons/daemon-a/work"
	before := l.call("GET", work, "daemon-a", nil, 200)
	joined := 0
	for _, raw := range jsonx.List(before, "items") {
		event := raw.(Object)
		if event["kind"] != model.WorkerJoinedNotice || event["worker_id"] != id {
			continue
		}
		joined++
		if event["session_name"] != "Reviewer" || event["tool"] != "codex" || event["router_only"] != true ||
			event["target_role"] != "router" || event["delivery_state"] != "queued" {
			t.Fatal("incorrect Router membership event", event)
		}
		for _, field := range []string{"text", "instruction", "cwd", "session_id", "registration_hash", "registration_grant"} {
			if jsonx.Has(event, field) {
				t.Fatalf("unexpected membership field %q", field)
			}
		}
	}
	if joined != 1 {
		t.Fatalf("expected one Worker join, got %d", joined)
	}
	l.write(l.space+"/workers/"+id+"/messages", l.router, "private-message", Object{"text": "Only in the worker inbox"}, 202)
	l.write(l.space+"/tasks", l.router, "private-task", Object{"worker_id": id, "instruction": "Worker only", "scope": l.scope}, 202)
	poll := func(token string, after any) Object {
		t.Helper()
		return l.call("GET", work+"?after="+string(protocol.JSONBytes(after)), token, nil, 200)
	}
	check := func(page Object, want int) {
		t.Helper()
		got := 0
		for _, raw := range jsonx.List(page, "items") {
			w := raw.(Object)
			if w["kind"] != "cooperative_inbox" {
				if w["inbox_worker_id"] == id || jsonx.Has(w, "cooperative_worker_id") {
					t.Fatal("worker payload exposed")
				}
				continue
			}
			if len(w) != 7 || w["inbox_worker_id"] != id || w["space_id"] != space || w["daemon_id"] != "daemon-a" ||
				w["membership_epoch"] != member["membership_epoch"] || jsonx.Num(w, "cursor") <= 0 || !strings.HasPrefix(jsonx.Str(w, "work_id"), "inbox_") {
				t.Fatalf("unexpected notification: %v", w)
			}
			got++
		}
		if got != want {
			t.Fatalf("got %d cooperative notices, want %d", got, want)
		}
	}
	page := poll("daemon-a", before["next_cursor"])
	check(page, 2)
	check(poll("daemon-peer", before["next_cursor"]), 0)
	check(poll("daemon-a", page["next_cursor"]), 0)
}
