package servertest

import (
	"strings"
	"testing"
	"time"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/service/coordination"
)

func TestCollabL1TaskUnknownKeepsRouterAvailable(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	_, listener := startDaemonTestServer(t, l.app, 0)
	DialDaemon(t, listener, "daemon-a", "/daemons/daemon-a/connect", nil, 101)
	waitDaemonActivity(t, l.app, "online")

	spaceID := strings.TrimPrefix(l.space, "/spaces/")
	registrationHash := rules.Digest([]byte("cooperative-proof"))
	member := l.write(l.space+"/cooperative-registrations", "daemon-a", "register-while-ready", Object{
		"session_id": "cs_recovery", "cwd": "/workspace/project", "display_name": "Cooperative Worker",
		"registration_hash": registrationHash,
	}, 200)
	cooperative := l.space + "/workers/" + jsonx.Str(member, "worker_id")
	workerToken := jsonx.Str(l.write("/tokens", "daemon-a", "issue-cooperative-token", Object{
		"role": "worker", "attach_mode": "cooperative", "space_id": spaceID, "session_id": "cs_recovery",
		"membership_epoch": member["membership_epoch"], "registration_hash": registrationHash,
	}, 200), "token")

	task, work := l.task()
	claim := l.write("/claims", "daemon-a", "claim-task", Object{
		"daemon_id": "daemon-a", "work_id": work["work_id"], "session_id": "terminal", "input_busy": false, "exclusive_turn": true,
	}, 200)
	events := "/claims/" + jsonx.Str(claim, "claim_id") + "/events"
	evidence := Object{"task_id": task["task_id"], "claim_id": claim["claim_id"], "session_id": "terminal", "turn_id": "turn"}
	l.write(events, "daemon-a", "start-task", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
	l.write(events, "daemon-a", "lose-task", Object{"seq": 2, "kind": "unknown", "evidence": evidence}, 200)
	l.write(events, "daemon-a", "lose-task-again", Object{"seq": 3, "kind": "unknown", "evidence": evidence}, 200)

	overview := l.call("GET", "/workbench"+l.space, "user-a", nil, 200)
	if jsonx.Obj(overview, "space")["state"] != "unknown" || overview["router_activity_state"] != "online" {
		t.Fatal(overview)
	}
	l.call("GET", l.space+"/log", l.router, nil, 200)
	refreshed := jsonx.Str(l.write("/tokens", "daemon-a", "refresh-router-during-task-unknown", Object{
		"role": "router", "space_id": strings.TrimPrefix(l.space, "/spaces/"), "claim_id": l.wakeClaim,
	}, 200), "token")
	message := l.write("/workbench"+l.space+"/messages", "user-a", "ask-while-unknown", Object{"text": "what happened?"}, 202)
	item := jsonx.Str(message, "message_id")
	l.call("GET", l.space+"/inbox/"+item, refreshed, nil, 200)
	l.write(l.space+"/inbox/"+item+"/ack", refreshed, "ack-while-unknown", Object{}, 200)
	l.write(l.space+"/messages/"+item+"/replies", refreshed, "reply-while-unknown", Object{"text": "Worker execution is being verified."}, 202)
	const messageText = "Please check your session."
	notice := l.write(cooperative+"/messages", refreshed, "send-while-unknown", Object{"text": messageText}, 202)
	path := cooperative + "/inbox/" + jsonx.Str(notice, "work_id")
	detail := jsonx.Obj(l.call("GET", path, workerToken, nil, 200), "data")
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

func TestCollabColdStartPreservesTaskAndApprovals(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	task, _ := l.task()
	create := func(request string) (string, Object) {
		t.Helper()
		spawn := l.write(l.space+"/spawns", l.router, request, Object{
			"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "review",
		}, 202)
		id := jsonx.Str(spawn, "spawn_id")
		path := "/workbench" + l.space + "/spawns/" + id
		return id, l.call("GET", path, "user-a", nil, 200)
	}
	approvedID, draft := create("cold-approved")
	pendingID, pending := create("cold-pending")
	approved := l.write("/workbench/approvals/"+approvedID, "user-a", "cold-decision",
		Object{"decision": "approve", "binding_hash": draft["binding_hash"]}, 200)
	taskPath := "/workbench" + l.space + "/tasks/" + jsonx.Str(task, "task_id")
	before := l.call("GET", taskPath, "user-a", nil, 200)
	for range 2 {
		l.reopen()
		for id, want := range map[string]Object{pendingID: pending, approvedID: approved} {
			live := l.call("GET", "/workbench"+l.space+"/spawns/"+id, "user-a", nil, 200)
			if !protocol.EqualJSON(live, want) {
				t.Fatal("approval identity, binding or decision changed during restart")
			}
		}
		if !protocol.EqualJSON(l.call("GET", taskPath, "user-a", nil, 200), before) {
			t.Fatal("task changed during restart")
		}
		l.call("GET", taskPath, l.router, nil, 403)
		l.call("GET", taskPath, l.worker, nil, 403)
	}
	*l.now = l.now.Add(coordination.TokenTTL + time.Second)
	l.reopen()
	l.call("GET", l.space, l.worker, nil, 403)
	l.call("GET", l.space, l.router, nil, 403)
	l.call("GET", taskPath, "user-a", nil, 200)
	l.write("/workbench/approvals/"+pendingID, "user-a", "cold-expired",
		Object{"decision": "approve", "binding_hash": pending["binding_hash"]}, 410)
}

func TestCollabRestartPreservesClaimsButHonorsGrantRevocation(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	task, work := l.task()
	claim := l.write("/claims", "daemon-a", "accept", Object{
		"daemon_id": "daemon-a", "work_id": work["work_id"], "session_id": "terminal",
		"input_busy": false, "exclusive_turn": true,
	}, 200)
	const poll = "/daemons/daemon-a/work"
	before := l.call("GET", poll, "daemon-a", nil, 200)
	epoch := jsonx.Str(before, "server_epoch")
	if epoch == "" || len(jsonx.List(before, "claims")) != 2 {
		t.Fatal("missing Router or Worker claim", before)
	}
	l.reopen()
	if after := l.call("GET", poll, "daemon-a", nil, 200); !protocol.EqualJSON(before, after) {
		t.Fatal("restart changed active claims or cursor", after)
	}
	l.call("GET", l.space, l.worker, nil, 200)
	l.call("GET", l.space+"/inbox", l.router, nil, 200)
	events := "/claims/" + jsonx.Str(claim, "claim_id") + "/events"
	l.write(events, "daemon-a", "delayed-start", Object{"seq": 1, "kind": "started", "evidence": Object{
		"claim_id": claim["claim_id"], "task_id": task["task_id"], "session_id": "terminal", "turn_id": "turn",
	}}, 200)
	l.write(l.space+"/decisions", l.router, "decision", Object{"question": "Continue?"}, 202)
	before = l.call("GET", poll, "daemon-a", nil, 200)
	l.reopen()
	if after := l.call("GET", poll, "daemon-a", nil, 200); !protocol.EqualJSON(before, after) || l.state() != "waiting_user" {
		t.Fatal("restart changed live execution or pending decision", after)
	}
	delete(l.registry, rules.Digest([]byte("daemon-a")))
	l.reopen()
	if l.app.ServerEpoch != epoch {
		t.Fatal("revoking one controller changed the database epoch")
	}
	l.call("GET", poll, "daemon-a", nil, 403)
	l.call("GET", l.space, l.worker, nil, 403)
	l.call("GET", l.space+"/inbox", l.router, nil, 403)
}

func TestCollabLegacyUpgradeRequiresFreshExecutionProof(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy bool
	}{{"process-local epoch", false}, {"legacy Worker-driven revocation", true}} {
		t.Run(tc.name, func(t *testing.T) {
			l := newCollabL1(t)
			l.setup()
			task, work := l.task()
			taskID := jsonx.Str(task, "task_id")
			taskPath := l.space + "/tasks/" + taskID
			cl := l.write("/claims", "daemon-a", "restart-claim", Object{"daemon_id": "daemon-a", "work_id": work["work_id"],
				"session_id": "terminal", "input_busy": false, "exclusive_turn": true}, 200)
			claimID := jsonx.Str(cl, "claim_id")
			events := "/claims/" + claimID + "/events"
			evidence := Object{"task_id": taskID, "session_id": "terminal", "claim_id": claimID, "turn_id": "running-turn"}
			l.write(events, "daemon-a", "restart-start", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
			poll := "/daemons/daemon-a/work"
			oldEpoch := jsonx.Str(l.call("GET", poll, "daemon-a", nil, 200), "server_epoch")
			// Simulate an installation predating durable collaboration epochs.
			if _, err := l.storage.Exec(`DROP TABLE collab_state`); err != nil {
				t.Fatal(err)
			}
			if tc.legacy {
				if _, err := l.storage.Exec(`UPDATE collab_claim SET data=json_set(data,'$.state','unknown','$.rewake_required',json('true'),'$.router_epoch',1)
 WHERE id=?`, l.wakeClaim); err != nil {
					t.Fatal(err)
				}
			}
			l.reopen()
			page := l.call("GET", poll, "daemon-a", nil, 200)
			epoch := jsonx.Str(page, "server_epoch")
			if epoch == "" || epoch == oldEpoch || l.state() != "unknown" {
				t.Fatal("upgrade did not invalidate legacy state", page)
			}
			route := "/claims/" + l.wakeClaim + "/events"
			routerProof := Object{"claim_id": l.wakeClaim, "session_id": "router-session", "state": "running", "verified": true, "server_epoch": epoch}
			l.call("GET", l.space+"/workers", l.router, nil, 403)
			l.write(route, "daemon-a", "current-router-reconcile", Object{"seq": 2, "kind": "reconcile", "evidence": routerProof}, 200)
			fresh := jsonx.Str(l.write("/tokens", "daemon-a", "restart-router", Object{"role": "router",
				"space_id": strings.TrimPrefix(l.space, "/spaces/"), "claim_id": l.wakeClaim}, 200), "token")
			if fresh == l.router || l.state() != "unknown" {
				t.Fatal("Router did not recover independently of the Worker")
			}
			l.call("GET", l.space+"/inbox", fresh, nil, 200)
			evidence["state"], evidence["verified"], evidence["server_epoch"] = "running", true, oldEpoch
			l.write(events, "daemon-a", "stale-worker-reconcile", Object{"seq": 2, "kind": "reconcile", "evidence": evidence}, 200)
			if got := jsonx.Obj(l.call("GET", "/workbench"+taskPath, "user-a", nil, 200), "task"); got["state"] != "unknown" {
				t.Fatal("stale proof changed execution state", got)
			}
			evidence["server_epoch"] = epoch
			l.write(events, "daemon-a", "current-worker-reconcile", Object{"seq": 3, "kind": "reconcile", "evidence": evidence}, 200)
			if l.state() != "running" {
				t.Fatal("Space did not recover after the Worker reconciliation")
			}
			l.reopen()
			if l.app.ServerEpoch != epoch || l.state() != "running" {
				t.Fatal("legacy migration ran twice")
			}
			l.call("GET", l.space+"/workers", fresh, nil, 200)
			l.call("GET", l.space, l.worker, nil, 403)
			l.write("/tokens", "daemon-a", "issue-worker", Object{
				"role": "worker", "space_id": strings.TrimPrefix(l.space, "/spaces/"), "session_id": "terminal",
				"cwd": "/workspace/project", "attach_proof_hash": rules.Digest([]byte("proof")),
			}, 403)
			worker := l.resignWorker("restart-worker")
			if worker == l.worker {
				t.Fatal("worker credential was reused")
			}
			l.call("GET", l.space, worker, nil, 200)
			for _, entry := range jsonx.List(l.call("GET", poll, "daemon-a", nil, 200), "claims") {
				if entry.(Object)["state"] != "started" {
					t.Fatal("claim was not recovered", entry)
				}
			}
		})
	}
}

func TestCollabRecoveredResultReissuesReportOnlyCredentialAfterRestart(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	task, work := l.task()
	taskID := jsonx.Str(task, "task_id")
	path := l.space + "/tasks/" + taskID
	cl := l.write("/claims", "daemon-a", "recover-result-claim", Object{"daemon_id": "daemon-a", "work_id": work["work_id"],
		"session_id": "terminal", "input_busy": false, "exclusive_turn": true}, 200)
	claimID := jsonx.Str(cl, "claim_id")
	events := "/claims/" + claimID + "/events"
	evidence := Object{"task_id": taskID, "session_id": "terminal", "claim_id": claimID, "turn_id": "running-turn"}
	binding := Object{"role": "worker", "space_id": strings.TrimPrefix(l.space, "/spaces/"), "session_id": "terminal",
		"cwd": "/workspace/project", "task_id": taskID, "claim_id": claimID}
	l.write("/tokens", "daemon-a", "no-proof-no-prior-issuance", binding, 403)
	binding["attach_proof_hash"] = rules.Digest([]byte("proof"))
	l.write("/tokens", "daemon-a", "issue-before-start", binding, 200)
	delete(binding, "attach_proof_hash")
	l.write(events, "daemon-a", "recover-result-start", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
	l.write(events, "daemon-a", "lost-execution", Object{"seq": 2, "kind": "unknown", "evidence": evidence}, 200)
	l.reopen()
	evidence["state"], evidence["verified"] = "succeeded", true
	l.write(events, "daemon-a", "recover-result-stop", Object{"seq": 3, "kind": "reconcile", "evidence": evidence}, 200)
	credential := jsonx.Str(l.write("/tokens", "daemon-a", "recover-result-token", binding, 200), "token")
	l.call("GET", "/workbench"+path, credential, nil, 403)
	l.write(path+"/artifacts", credential, "report-only-no-upload", Object{}, 403)
	report := Object{"seq": 1, "kind": "result", "evidence": evidence, "summary": "Recovered summary"}
	l.write(path+"/reports", credential, "stable-recovered-result", report, 200)
	l.write(path+"/reports", credential, "stable-recovered-result", report, 200)
	got := l.call("GET", "/workbench"+path, "user-a", nil, 200)
	if jsonx.Obj(got, "task")["result_received"] != true || jsonx.Obj(got, "task")["execution_stopped"] != true ||
		jsonx.Obj(got, "result")["summary"] != report["summary"] {
		t.Fatal(got)
	}
}
