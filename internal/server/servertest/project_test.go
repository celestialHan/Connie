package servertest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/handler"
	"connie/internal/server/model"
)

func TestCollabDeleteProject(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	space := strings.TrimPrefix(l.space, "/spaces/")
	path := "/workbench" + l.space + "/delete"
	if err := l.transact(context.Background(), func(tx *sql.Tx) error {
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
		if got := l.write(path, "user-a", request, Object{}, 200); !protocol.EqualJSON(got, want) {
			t.Fatal(got)
		}
	}
	l.call("GET", "/workbench"+l.space, "user-a", nil, 403)
	l.call("GET", l.space, l.router, nil, 403)
	l.write("/claims", "daemon-a", "task-after-delete", claim, 404)
	if got := l.call("GET", "/workbench/spaces", "user-a", nil, 200); len(jsonx.List(got, "items")) != 1 || jsonx.Str(jsonx.List(got, "items")[0].(Object), "space_id") != "another-project" {
		t.Fatal(got)
	}
	if got := l.call("GET", "/daemons/daemon-a/work", "daemon-a", nil, 200); len(jsonx.List(got, "items")) != 0 || len(jsonx.List(got, "claims")) != 0 {
		t.Fatal(got)
	}
	l.reopen()
	l.call("GET", "/workbench"+l.space, "user-a", nil, 403)
}

func TestCollabDeleteProjectWaitsForClaimedTask(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	_, item := l.task()
	l.write("/claims", "daemon-a", "task-claim", Object{
		"daemon_id": "daemon-a", "work_id": item["work_id"], "session_id": "terminal",
		"input_busy": false, "exclusive_turn": true,
	}, 200)
	if got := l.write("/workbench"+l.space+"/delete", "user-a", "delete", Object{}, 409); jsonx.Str(got, "code") != "not_ready" {
		t.Fatal(got)
	}
	l.call("GET", "/workbench"+l.space, "user-a", nil, 200)
}

func TestCollabL1CreateProject(t *testing.T) {
	l := newCollabL1(t)
	daemonA := l.registry[rules.Digest([]byte("daemon-a"))]
	daemonPeer := l.registry[rules.Digest([]byte("daemon-peer"))]
	daemonB := l.registry[rules.Digest([]byte("daemon-b"))]
	daemonA["owner_id"], daemonPeer["owner_id"], daemonB["owner_id"] = "local-user", "local-user", "local-user"
	l.registry[rules.Digest([]byte("user-a"))]["subject"] = "local-user"

	const host = "127.0.0.1:8787"
	body := Object{"request_id": "new-project", "name": "Project name"}
	post := func(origin, site, listener string, status int) Object {
		t.Helper()
		req := httptest.NewRequest("POST", "http://"+host+collabURL+"/workbench/spaces", bytes.NewReader(protocol.JSONBytes(body)))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.Header.Set("Sec-Fetch-Site", site)
		req = req.WithContext(handler.ListenerContext(req.Context(), &net.TCPAddr{IP: net.ParseIP(listener), Port: 8787}))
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
	post("", "", "127.0.0.1", 403)
	post("https://external.example", "", "127.0.0.1", 403)
	post(origin, "cross-site", "127.0.0.1", 403)
	post(origin, "", "0.0.0.0", 403)
	l.call("POST", "/spaces", "", body, 403)
	l.call("POST", "/workbench/spaces", "daemon-a", body, 403)
	if out := l.call("POST", "/workbench/spaces", "user-b", body, 409); jsonx.Str(out, "code") != "not_ready" {
		t.Fatal(out)
	}
	if out := post(origin, "", "127.0.0.1", 409); jsonx.Str(out, "code") != "not_ready" {
		t.Fatal(out)
	}

	daemonB["expires_at"] = json.Number(fmt.Sprint(l.now.UnixMilli()))
	daemonPeer["scope"] = Object{"directories": []any{"/workspace"}, "actions": []any{"edit"}}
	if out := post(origin, "", "127.0.0.1", 409); jsonx.Str(out, "code") != "not_ready" {
		t.Fatal(out)
	}
	daemonPeer["scope"] = Object{"actions": []any{"edit"}, "directories": []any{"/workspace/project"}}
	body["scope"] = l.scope
	post(origin, "", "127.0.0.1", 400)
	l.call("POST", "/workbench/spaces", "user-a", body, 400)
	delete(body, "scope")
	l.call("POST", "/workbench/spaces", "user-a", Object{"request_id": body["request_id"]}, 400)
	if got := l.call("POST", "/workbench/spaces", "user-a", Object{"request_id": "old-field", "goal": "Legacy input"}, 400); got["code"] != "invalid_request" {
		t.Fatal(got)
	}
	if got := l.call("POST", "/workbench/spaces", "user-a", Object{"request_id": "bad-name", "name": "a/b"}, 400); got["code"] != "invalid_display_name" {
		t.Fatal(got)
	}

	out := post(origin, "", "127.0.0.1", 201)
	spaceID := jsonx.Str(out, "space_id")
	if !protocol.ValidID(spaceID) || !protocol.EqualJSON(out, Object{"space_id": spaceID, "project_id": spaceID, "name": body["name"], "state": "ready"}) {
		t.Fatal(out)
	}
	l.reopen()
	for _, replay := range []Object{post(origin, "", "127.0.0.1", 201), l.call("POST", "/workbench/spaces", "user-a", body, 201)} {
		if !protocol.EqualJSON(out, replay) {
			t.Fatal(replay)
		}
	}
	if got := jsonx.List(l.call("GET", "/workbench/spaces", "user-a", nil, 200), "items"); len(got) != 1 || !protocol.EqualJSON(got[0], out) {
		t.Fatal(got)
	}
	l.call("GET", "/workbench/spaces/"+spaceID, "user-b", nil, 403)
	body["name"] = "Different project name"
	if conflict := post(origin, "", "127.0.0.1", 409); jsonx.Str(conflict, "code") != "conflict" {
		t.Fatal(model.Conflict)
	}

	if err := l.transact(t.Context(), func(tx *sql.Tx) error {
		space, err := dal.CollabGet(tx, dal.Spaces, spaceID)
		if err != nil {
			return err
		}
		if space["owner_id"] != "local-user" || space["initiator"] != "local-user" || space["daemon_id"] != "daemon-a" || !protocol.EqualJSON(space["scope"], l.scope) {
			t.Error(space)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l.space = "/spaces/" + spaceID
	var introductions []string
	for _, entry := range jsonx.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items") {
		event := entry.(Object)
		if event["kind"] != "reply" {
			continue
		}
		data := jsonx.Obj(event, "data")
		if data["router_intro"] != true || !protocol.ValidID(data["work_id"]) || jsonx.Has(data, "reply_id") || jsonx.Has(data, "delivery_id") {
			t.Fatalf("introduction is not a log-only Router reply: %v", event)
		}
		introductions = append(introductions, jsonx.Str(data, "text"))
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
	work := jsonx.List(l.call("GET", "/daemons/daemon-a/work?after=0", "daemon-a", nil, 200), "items")
	if len(work) != 2 || work[0].(Object)["kind"] != "wake" || work[1].(Object)["work_id"] != message["message_id"] {
		t.Fatalf("want one wake followed by the message, got %v", work)
	}
	claim := l.write("/claims", "daemon-a", "claim-router", Object{"daemon_id": "daemon-a", "work_id": work[0].(Object)["work_id"]}, 200)
	claimID := jsonx.Str(claim, "claim_id")
	l.write("/claims/"+claimID+"/events", "daemon-a", "start-router", Object{
		"seq": 1, "kind": "started", "evidence": Object{"session_id": "router-session"},
	}, 200)
	token := jsonx.Str(l.write("/tokens", "daemon-a", "issue-router", Object{
		"role": "router", "space_id": spaceID, "claim_id": claimID,
	}, 200), "token")
	l.write(l.space+"/messages/"+jsonx.Str(message, "message_id")+"/replies", token, "router-reply", Object{"text": "hello user"}, 202)
	if members := jsonx.List(l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200), "workers"); len(members) != 0 {
		t.Fatalf("unexpected Workers: %v", members)
	}
}

func TestExistingUserProjectQueuesRouterOnFirstMessage(t *testing.T) {
	l := newCollabL1(t)
	l.space = "/spaces/old-user-project"
	if err := l.transact(t.Context(), func(tx *sql.Tx) error {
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
	work := jsonx.List(l.call("GET", "/daemons/daemon-a/work?after=0", "daemon-a", nil, 200), "items")
	if len(work) != 3 || work[0].(Object)["kind"] != "wake" ||
		work[1].(Object)["kind"] != "message" || work[2].(Object)["kind"] != "message" || l.state() != "ready" {
		t.Fatalf("want one wake before the two messages, got %v", work)
	}
}

func TestCollabL1WorkerCreateSpaceScope(t *testing.T) {
	l := newCollabL1(t)
	token := jsonx.Str(l.write("/tokens", "daemon-a", "issue-create", Object{
		"role": "worker", "session_id": "terminal", "create_request": "create", "cwd": "/workspace/project", "scope": l.scope,
	}, 200), "token")
	l.write("/workbench/spaces", token, "create", Object{"name": "worker project", "scope": l.scope}, 403)
	l.write("/spaces", token, "another-request", Object{"name": "worker project", "scope": l.scope}, 403)
	l.write("/spaces", token, "create", Object{"name": "worker project"}, 400)
	outside := Object{"directories": []any{"/workspace"}, "actions": []any{"edit"}}
	l.write("/spaces", token, "create", Object{"name": "worker project", "scope": outside}, 403)
	out := l.write("/spaces", token, "create", Object{"name": "worker project", "scope": l.scope}, 201)
	if out["initiator"] != rules.WorkerSubject("daemon-a", "owner", "terminal", "") || out["owner_id"] != "owner" || out["daemon_id"] != "daemon-a" ||
		out["state"] != "awaiting_attach" || jsonx.Has(out, "project_id") || !protocol.EqualJSON(out["scope"], l.scope) {
		t.Fatal(out)
	}
}

func TestCollabProjectRename(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	l.write("/workbench"+l.space+"/router/rename", "user-a", "set-router-name", Object{"session_name": "协调员"}, 200)
	path := "/workbench" + l.space + "/rename"
	l.write(path, "user-b", "nonowner", Object{"name": "Other project"}, 403)
	l.write(path, l.router, "router", Object{"name": "Other project"}, 403)
	l.write("/workbench/spaces/missing-project/rename", "user-a", "missing", Object{"name": "Other project"}, 404)

	for _, body := range []Object{{}, {"name": nil}, {"name": ""}, {"name": 42}, {"goal": "Old field"}, {"name": "Project", "scope": l.scope}} {
		if got := l.write(path, "user-a", "bad-shape", body, 400); got["code"] != "invalid_request" {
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
			jsonx.Has(got, "goal") || jsonx.Has(got, "daemon_id") || jsonx.Has(got, "owner_id") {
			t.Fatal(got)
		}
	}
	body := Object{"name": "  Cafe\u0301 · 项目  "}
	got := l.write(path, "user-a", "rename", body, 200)
	assertProject(got)
	l.write(path, "user-a", "rename", Object{"name": "其他项目"}, 409)
	l.reopen()
	if replay := l.write(path, "user-a", "rename", body, 200); !protocol.EqualJSON(replay, got) {
		t.Fatal(replay)
	}
	assertProject(jsonx.Obj(l.call("GET", "/workbench"+l.space, "user-a", nil, 200), "space"))
	items := jsonx.List(l.call("GET", "/workbench/spaces", "user-a", nil, 200), "items")
	if len(items) != 1 {
		t.Fatal(items)
	}
	assertProject(items[0].(Object))
}

func TestCollabLegacyProjectName(t *testing.T) {
	l := newCollabL1(t)
	const id = "legacy-project"
	if err := l.transact(t.Context(), func(tx *sql.Tx) error {
		// Insert the old shape directly, bypassing the current record writer.
		_, err := tx.Exec("INSERT INTO collab_space(id,data) VALUES(?,?)", id, protocol.JSONBytes(Object{
			"space_id": id, "goal": "旧项目名称", "scope": l.scope,
			"owner_id": "owner", "daemon_id": "daemon-a", "state": "ready", "initiator": "owner",
		}))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	detail := jsonx.Obj(l.call("GET", "/workbench/spaces/"+id, "user-a", nil, 200), "space")
	items := jsonx.List(l.call("GET", "/workbench/spaces", "user-a", nil, 200), "items")
	if len(items) != 1 {
		t.Fatal(items)
	}
	for _, got := range []Object{detail, items[0].(Object)} {
		if got["name"] != "旧项目名称" || jsonx.Has(got, "goal") {
			t.Fatal(got)
		}
	}
	l.write("/workbench/spaces/"+id+"/rename", "user-a", "rename-old", Object{"name": "新项目名称"}, 200)
	if err := l.transact(t.Context(), func(tx *sql.Tx) error {
		var raw []byte
		if err := tx.QueryRow("SELECT data FROM collab_space WHERE id=?", id).Scan(&raw); err != nil {
			return err
		}
		record, err := dal.CollabObject(raw)
		if err == nil && (record["name"] != "新项目名称" || jsonx.Has(record, "goal")) {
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
			l.registry[rules.Digest([]byte(secret))] = Object{"role": "user", "subject": "other"}
			l.registry[rules.Digest([]byte("daemon-b"))]["expires_at"] = json.Number(fmt.Sprint(l.now.UnixMilli()))

			bearer := "user-a"
			path := "/workbench/spaces"
			current := Object{"request_id": requestID, "name": projectName}
			legacy := Object{"request_id": requestID, "goal": projectName}
			if test.role == "worker" {
				path = "/spaces"
				bearer = jsonx.Str(l.write("/tokens", "daemon-a", "issue-legacy-create", Object{
					"role": "worker", "session_id": "terminal", "create_request": requestID,
					"cwd": "/workspace/project", "scope": l.scope,
				}, 200), "token")
				current["scope"], legacy["scope"] = l.scope, l.scope
			}
			if got := l.call("POST", path, bearer, legacy, 400); got["code"] != "invalid_request" {
				t.Fatal(got)
			}
			want := l.call("POST", path, bearer, current, 201)
			want["name"] = projectName + " /[redacted]"
			if err := l.transact(t.Context(), func(tx *sql.Tx) error {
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
					rules.Digest(protocol.JSONBytes(legacy)), protocol.JSONBytes(cached), operation, requestID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			first, second := current, legacy
			if test.field == "goal" {
				first, second = legacy, current
			}
			for _, replay := range []Object{first, second} {
				if got := l.call("POST", path, bearer, replay, 201); !protocol.EqualJSON(got, want) {
					t.Fatalf("%s replay for %v = %v, want %v", path, replay, got, want)
				}
			}
			current["name"] = "Different name"
			if got := l.call("POST", path, bearer, current, 409); got["code"] != "conflict" {
				t.Fatal(got)
			}
		})
	}
}

func TestCollabRestartMigratesLegacyProjectNames(t *testing.T) {
	l := newCollabL1(t)
	states := []string{"running", "waiting_user"}
	if err := l.transact(t.Context(), func(tx *sql.Tx) error {
		for _, state := range states {
			record := Object{"space_id": state, "goal": "Legacy name", "state": state}
			if _, err := tx.Exec("INSERT INTO collab_space(id,data) VALUES(?,?)", state, protocol.JSONBytes(record)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l.reopen()
	if err := l.transact(t.Context(), func(tx *sql.Tx) error {
		for _, state := range states {
			var raw []byte
			if err := tx.QueryRow("SELECT data FROM collab_space WHERE id=?", state).Scan(&raw); err != nil {
				return err
			}
			record, err := dal.CollabObject(raw)
			if err != nil {
				return err
			}
			want := Object{"space_id": state, "name": "Legacy name", "state": state}
			if !protocol.EqualJSON(record, want) {
				return fmt.Errorf("stored %s record = %v, want %v", state, record, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
