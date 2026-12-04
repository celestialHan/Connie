package handler

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/service"
)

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
