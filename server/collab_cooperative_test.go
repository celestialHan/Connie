package server

import "testing"

func TestCooperativeClaimReportAndDetach(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	space := str(l.call("GET", l.space, "user-a", nil, 200)["space"].(Object), "space_id")
	const session = "logical-session"
	registration := collabDigest([]byte("synthetic-registration"))
	member := l.write(l.space+"/cooperative-registrations", "daemon-a", "coop-register", Object{"session_id": session,
		"cwd": "/workspace/project", "registration_hash": registration, "display_name": "Local pair"}, 201)
	worker := str(member, "worker_id")
	if member["registration_hash"] != nil || str(member, "attach_mode") != "cooperative" || worker == "" {
		t.Fatal(member)
	}
	issue := func(req, task, claim string) string {
		fields := Object{"role": "worker", "attach_mode": "cooperative", "space_id": space, "worker_id": worker,
			"session_id": session, "registration_hash": registration, "membership_epoch": member["membership_epoch"]}
		if task != "" {
			fields["task_id"], fields["claim_id"] = task, claim
		}
		return str(l.write("/tokens", "daemon-a", req, fields, 200), "token")
	}
	token := issue("coop-member", "", "")
	task := str(l.write(l.space+"/tasks", l.router, "coop-dispatch", Object{"worker_id": worker, "instruction": "read files", "scope": l.scope}, 202), "task_id")
	base := l.space + "/workers/" + worker
	inbox := l.call("GET", base+"/inbox", token, nil, 200)
	if items := list(inbox, "items"); len(items) != 1 || str(items[0].(Object), "task_id") != task {
		t.Fatal(inbox)
	}
	claim := str(l.write(base+"/claims", token, "coop-claim", Object{"task_id": task}, 202), "claim_id")
	resultToken := issue("coop-task", task, claim)
	reports := l.space + "/tasks/" + task + "/reports"
	l.write(reports, resultToken, "coop-fake-evidence", Object{"seq": 1, "kind": "result", "evidence": Object{"state": "succeeded", "turn_id": "fabricated", "verified": true}}, 403)
	detach := l.write(base+"/detach", token, "coop-detach", Object{}, 202)
	if str(detach, "state") != "detaching" {
		t.Fatal(detach)
	}
	l.write(reports, resultToken, "coop-progress", Object{"seq": 1, "kind": "progress", "summary": "reviewing"}, 200)
	payload := Object{"seq": 2, "kind": "result", "summary": "reviewed", "evidence": Object{"state": "succeeded"}}
	l.write(reports, resultToken, "coop-report", payload, 200)
	l.write(reports, issue("coop-replay-token", task, claim), "coop-report", payload, 200)
	taskView := l.call("GET", l.space+"/tasks/"+task, "user-a", nil, 200)
	if obj(taskView, "task") != nil {
		taskView = obj(taskView, "task")
	}
	if str(taskView, "completion_basis") != "self_report" || taskView["execution_stopped"] == true || str(taskView, "state") != "succeeded" {
		t.Fatal(taskView)
	}
	l.call("GET", base+"/inbox", token, nil, 409)
	newer := l.write(l.space+"/cooperative-registrations", "daemon-a", "coop-reregister", Object{"session_id": session,
		"cwd": "/workspace/project", "registration_hash": registration, "display_name": "Local pair"}, 201)
	if num(newer, "membership_epoch") <= num(member, "membership_epoch") {
		t.Fatal(newer)
	}
	l.call("GET", base+"/inbox", token, nil, 403)
}
