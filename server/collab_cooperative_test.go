package server

import (
	"strings"
	"testing"
)

func TestCooperativeMembershipLifecycle(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	space := strings.TrimPrefix(l.space, "/spaces/")
	register := func(session, nonce, secret, cwd string, status int) Object {
		return l.write(l.space+"/cooperative-registrations", "daemon-a", nonce, Object{
			"session_id": session, "cwd": cwd, "display_name": "项目 · " + session, "registration_hash": collabDigest([]byte(secret)),
		}, status)
	}
	a := register("cs_a", "register-a", "secret-a", "/workspace/project", 200)
	b := register("cs_b", "register-b", "secret-b", "/workspace/project", 200)
	outside := register("cs_out", "register-out", "secret-out", "/another/project", 200)
	if a["worker_id"] == b["worker_id"] || outside["execution_eligible"] != false || a["router_state"] != "available" ||
		obj(a, "capabilities")["exclusive_turn"] != false || has(a, "registration_hash") {
		t.Fatal(a, b, outside)
	}
	if !same(a, register("cs_a", "register-a", "secret-a", "/workspace/project", 200)) {
		t.Fatal("registration replay changed")
	}
	register("cs_a", "register-a", "secret-a", "/another/project", 409)
	l.write(l.space+"/cooperative-registrations", "user-a", "user-register", Object{}, 403)
	l.write(l.space+"/cooperative-registrations", "daemon-a", "fake-proof", Object{
		"session_id": "cs_forged", "cwd": "/workspace/project", "display_name": "Worker", "registration_hash": collabDigest([]byte("secret")),
		"attach_proof": "fake", "exclusive": true,
	}, 400)
	fields := func(session, secret string, epoch any) Object {
		return Object{"space_id": space, "session_id": session, "registration_hash": collabDigest([]byte(secret)), "membership_epoch": epoch}
	}
	issue := func(session, secret, nonce string, epoch any, task, claim string, status int) string {
		body := fields(session, secret, epoch)
		body["role"], body["attach_mode"] = "worker", cooperative
		if task != "" {
			body["task_id"], body["claim_id"] = task, claim
		}
		return str(l.write("/tokens", "daemon-a", nonce, body, status), "token")
	}
	peer := fields("cs_a", "secret-a", a["membership_epoch"])
	peer["role"], peer["attach_mode"] = "worker", cooperative
	l.write("/tokens", "daemon-peer", "peer-forged", peer, 403)
	token := issue("cs_a", "secret-a", "member-a", a["membership_epoch"], "", "", 200)
	tokenB := issue("cs_b", "secret-b", "member-b", b["membership_epoch"], "", "", 200)
	worker := l.space + "/workers/" + str(a, "worker_id")
	l.write("/tokens", token, "no-issue", Object{}, 403)
	l.write(l.space+"/attachments", token, "no-attachment", Object{}, 403)
	l.call("GET", worker+"/inbox", tokenB, nil, 403)
	l.write(l.space+"/tasks", l.router, "outside", Object{"worker_id": outside["worker_id"], "instruction": "scope", "scope": l.scope}, 403)
	dispatch := func(request string) Object {
		return l.write(l.space+"/tasks", l.router, request, Object{"worker_id": a["worker_id"], "instruction": "work", "scope": l.scope}, 202)
	}
	task := dispatch("self-task")
	tid := str(task, "task_id")
	taskPath := l.space + "/tasks/" + tid
	if task["delivery_state"] != "waiting_for_claim" {
		t.Fatal(task)
	}
	inbox := l.call("GET", worker+"/inbox", token, nil, 200)
	items := list(inbox, "items")
	if len(items) != 1 {
		t.Fatal(inbox)
	}
	item := obj(items[0].(Object), "data")
	l.write("/claims", "daemon-a", "no-controlled-claim", Object{"daemon_id": "daemon-a", "work_id": item["work_id"]}, 409)
	l.write(taskPath+"/steer", l.router, "no-steer", Object{"instruction": "stop"}, 409)
	for _, raw := range list(l.call("GET", "/daemons/daemon-a/work", "daemon-a", nil, 200), "items") {
		if raw.(Object)["work_id"] == item["work_id"] {
			t.Fatal("cooperative task entered daemon queue")
		}
	}
	l.write(worker+"/claims", token, "early-claim", Object{"task_id": tid}, 409)
	l.write(l.space+"/cooperative-registrations", "daemon-a", "bad-name", Object{"session_id": "cs_cam",
		"cwd": "/workspace/project", "display_name": "bad\u202eName", "registration_hash": collabDigest([]byte("name"))}, 400)
	prepare := fields("cs_a", "secret-a", a["membership_epoch"])
	delete(prepare, "space_id")
	prepare["cwd"] = "/workspace/project"
	l.write(taskPath+"/cooperative-prepare", "daemon-a", "approve-cwd", prepare, 200)
	claim := l.write(worker+"/claims", token, "self-claim", Object{"task_id": tid}, 200)
	if !same(claim, l.write(worker+"/claims", token, "self-claim", Object{"task_id": tid}, 200)) || has(claim, "turn_id") {
		t.Fatal(claim)
	}
	taskToken := issue("cs_a", "secret-a", "task-token", a["membership_epoch"], tid, str(claim, "claim_id"), 200)
	l.call("GET", worker+"/inbox", taskToken, nil, 403)
	l.write(taskPath+"/reports", token, "no-member-report", Object{"seq": 1, "kind": "progress"}, 403)
	l.write(taskPath+"/reports", taskToken, "progress", Object{"seq": 1, "kind": "progress", "summary": "working"}, 200)
	question := l.write(l.space+"/questions", token, "ask", Object{"text": "Need a decision"}, 202)
	answer := l.write(l.space+"/messages/"+str(question, "work_id")+"/replies", l.router, "answer", Object{"text": "Proceed"}, 202)
	page := l.call("GET", worker+"/inbox?after="+string(jsonBytes(inbox["cursor"])), token, nil, 200)
	if len(list(page, "items")) != 1 {
		t.Fatal(page)
	}
	l.write(worker+"/inbox/"+str(answer, "work_id")+"/ack", token, "ack", Object{}, 200)
	other := l.call("GET", l.space+"/workers/"+str(b, "worker_id")+"/inbox", tokenB, nil, 200)
	if len(list(other, "items")) != 0 {
		t.Fatal(other)
	}
	queued := dispatch("later-task")
	detach := l.write(worker+"/detach", token, "detach", Object{}, 202)
	if detach["state"] != "detaching" {
		t.Fatal(detach)
	}
	l.write(worker+"/claims", token, "late-claim", Object{"task_id": queued["task_id"]}, 409)
	l.reopen()
	l.call("GET", worker+"/inbox", token, nil, 403)
	taskToken = issue("cs_a", "secret-a", "task-renewed", a["membership_epoch"], tid, str(claim, "claim_id"), 200)
	evidence := Object{"source": "self_report", "work_finished": true, "state": "succeeded", "task_id": tid, "claim_id": claim["claim_id"], "session_id": "cs_a", "membership_epoch": a["membership_epoch"]}
	result := Object{"seq": 2, "kind": "result", "evidence": evidence, "summary": "done"}
	evidence["verified"] = true
	l.write(taskPath+"/reports", taskToken, "forged-report", result, 400)
	delete(evidence, "verified")
	ack := l.write(taskPath+"/reports", taskToken, "result", result, 200)
	if !same(ack, l.write(taskPath+"/reports", taskToken, "result", result, 200)) {
		t.Fatal(ack)
	}
	result["summary"] = "different"
	l.write(taskPath+"/reports", taskToken, "conflicting-result", result, 409)
	view := obj(l.call("GET", taskPath, "user-a", nil, 200), "task")
	if view["completion_basis"] != "self_report" || view["self_reported_finished"] != true || view["execution_stopped"] == true {
		t.Fatal(view)
	}
	workers := l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200)
	if strings.Contains(string(jsonBytes(workers)), "registration_hash") || !strings.Contains(string(jsonBytes(workers)), "项目 · cs_a") {
		t.Fatal(workers)
	}
	register("cs_a", "register-a", "secret-a", "/workspace/project", 403)
	register("cs_a", "reuse-secret", "secret-a", "/workspace/project", 403)
	again := register("cs_a", "reattach", "new-secret", "/workspace/project", 200)
	if num(again, "membership_epoch") != num(a, "membership_epoch")+1 {
		t.Fatal(again)
	}
	l.write(taskPath+"/reports", taskToken, "result", result, 403)
	issue("cs_a", "secret-a", "stale-secret", again["membership_epoch"], "", "", 403)
	issue("cs_a", "new-secret", "stale-task", again["membership_epoch"], tid, str(claim, "claim_id"), 403)
}
