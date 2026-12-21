package servertest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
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
		for _, raw := range jsonx.List(log, "items") {
			entry := raw.(Object)
			if jsonx.Obj(entry, "data")[field] == id {
				return entry["cursor"]
			}
		}
		t.Fatalf("missing %s %v in conversation log", field, id)
		return nil
	}

	original := l.write(pmo, "user-a", "original", Object{"text": "Review the logs"}, 202)
	answer := l.write(space+"/messages/"+jsonx.Str(original, "message_id")+"/replies", l.router, "router-answer",
		Object{"text": "这里有两条记录。\n" + strings.Repeat("详", 260)}, 202)
	answerCursor := cursorFor("reply_id", answer["reply_id"])
	body := Object{"text": "Please explain the second one", "reply_to_cursor": answerCursor}
	followup := l.write(pmo, "user-a", "answer-followup", body, 202)
	if !protocol.EqualJSON(followup, l.write(pmo, "user-a", "answer-followup", body, 202)) {
		t.Fatal("replay did not return the same quoted message")
	}
	quote := jsonx.Obj(followup, "reply_to")
	if quote["cursor"] != answerCursor || !strings.HasPrefix(jsonx.Str(quote, "text"), "这里有两条记录。 详") ||
		len([]rune(jsonx.Str(quote, "text"))) != 240 {
		t.Fatal("invalid persisted Router excerpt", quote)
	}
	routerItem := jsonx.Obj(l.call("GET", space+"/inbox/"+jsonx.Str(followup, "delivery_id"), l.router, nil, 200), "data")
	if !protocol.EqualJSON(quote, jsonx.Obj(routerItem, "reply_to")) || routerItem["text"] != body["text"] {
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
		"registration_hash": rules.Digest([]byte("other-quote-proof")),
	}, 200)
	l.write("/workbench"+space+"/workers/"+jsonx.Str(other, "worker_id")+"/messages",
		"user-a", "cross-worker", workerReply, 409)
	sent := l.write(workerMessages, "user-a", "worker-followup", workerReply, 202)
	workerQuote := jsonx.Obj(sent, "reply_to")
	if workerQuote["cursor"] != workerCursor || workerQuote["text"] != "Inspect this task" {
		t.Fatal("wrong Worker quote", sent)
	}
	received := jsonx.Obj(l.call("GET", worker+"/inbox/"+jsonx.Str(sent, "work_id"), l.worker, nil, 200), "data")
	if !protocol.EqualJSON(workerQuote, jsonx.Obj(received, "reply_to")) {
		t.Fatal("Worker inbox lost the quote")
	}

	privateCursor := cursorFor("work_id", sent["work_id"])
	// The old Router copy must stay hidden even when upgrading a populated database.
	legacy := Object{"space_id": strings.TrimPrefix(space, "/spaces/"), "work_id": "old-notice", "source_work_id": sent["work_id"], "router_only": true, "target_role": "router", "text": "legacy private payload", "kind": "worker_message_notice", "reply_to": workerQuote}
	result, err := l.storage.Exec(`INSERT INTO collab_event(space_id,stream,seq,kind,data) VALUES(?,'notice:old-notice',1,'worker_message_notice',?)`, legacy["space_id"], protocol.JSONBytes(legacy))
	if err != nil {
		t.Fatal(err)
	}
	oldCursor, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"/inbox", "/log"} {
		raw := string(protocol.JSONBytes(l.call("GET", space+suffix, l.router, nil, 200)))
		if strings.Contains(raw, "legacy private payload") || strings.Contains(raw, "Inspect the latest version") {
			t.Fatalf("private text visible to Router via %s", suffix)
		}
	}
	l.call("GET", space+"/inbox/old-notice", l.router, nil, 403)
	l.write(pmo, "user-a", "old-source", Object{"text": "reply", "reply_to_cursor": oldCursor}, 409)
	l.write(pmo, "user-a", "private-source", Object{"text": "reply", "reply_to_cursor": privateCursor}, 409)
	quotes := map[any]Object{followup["message_id"]: quote, sent["work_id"]: workerQuote}
	for _, raw := range jsonx.List(l.call("GET", "/workbench"+space+"/log", "user-a", nil, 200), "items") {
		data := jsonx.Obj(raw.(Object), "data")
		for _, field := range []string{"message_id", "work_id"} {
			if expected := quotes[data[field]]; expected != nil {
				if !protocol.EqualJSON(expected, jsonx.Obj(data, "reply_to")) {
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
	taskID := jsonx.Str(task, "task_id")
	claim := l.write("/claims", "daemon-a", "quote-result-claim", Object{
		"daemon_id": "daemon-a", "work_id": work["work_id"], "session_id": "terminal", "input_busy": false, "exclusive_turn": true,
	}, 200)
	claimID := jsonx.Str(claim, "claim_id")
	evidence := Object{"task_id": taskID, "claim_id": claimID, "session_id": "terminal", "turn_id": "quote-turn"}
	l.write("/claims/"+claimID+"/events", "daemon-a", "quote-result-start", Object{"seq": 1, "kind": "started", "evidence": evidence}, 200)
	taskToken := jsonx.Str(l.write("/tokens", "daemon-a", "quote-result-token", Object{
		"role": "worker", "session_id": "terminal", "space_id": strings.TrimPrefix(space, "/spaces/"), "task_id": taskID,
		"claim_id": claimID, "cwd": "/workspace/project", "attach_proof_hash": rules.Digest([]byte("proof")),
	}, 200), "token")
	evidence["state"] = "succeeded"
	const summary = "Worker result to quote"
	l.write(space+"/tasks/"+taskID+"/reports", taskToken, "quote-result-report",
		Object{"seq": 1, "kind": "result", "summary": summary, "artifact_ids": []string{}, "evidence": evidence}, 200)
	resultReply := l.write(workerMessages, "user-a", "quote-result-reply",
		Object{"text": "Review this result again", "reply_to_cursor": cursorFor("summary", summary)}, 202)
	if jsonx.Str(jsonx.Obj(resultReply, "reply_to"), "text") != summary {
		t.Fatal("task result could not be quoted in its Worker conversation")
	}

	if _, err := l.storage.Exec(`INSERT INTO collab_space(id,data)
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
		"registration_hash": rules.Digest([]byte("direct-proof")),
	}, 200)
	cooperativeID := jsonx.Str(register, "worker_id")
	cooperative := l.space + "/workers/" + cooperativeID
	token := jsonx.Str(l.write("/tokens", "daemon-a", "issue-direct-target", Object{
		"role": "worker", "attach_mode": "cooperative", "space_id": spaceID, "session_id": "cs_direct",
		"membership_epoch": register["membership_epoch"], "registration_hash": rules.Digest([]byte("direct-proof")),
	}, 200), "token")
	if _, err := l.storage.Exec(`INSERT INTO collab_space(id,data)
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
		bytes.NewReader(protocol.JSONBytes(Object{"request_id": "cross-origin", "text": "denied"})))
	crossOrigin.Header.Set("Origin", "http://localhost")
	crossOrigin.Header.Set("Content-Type", "application/json")
	crossOrigin.Header.Set("Authorization", "Bearer user-a")
	recorder := httptest.NewRecorder()
	l.app.ServeHTTP(recorder, crossOrigin)
	l.expect(recorder, 403)
	for _, workerPath := range []string{controlled, cooperative} {
		l.write("/workbench"+workerPath+"/messages", "user-a", "too-large",
			Object{"text": strings.Repeat("x", coordination.MaxCooperativeInboxItem)}, 413)
	}
	if overview := l.call("GET", "/workbench"+l.space, "user-a", nil, 200); overview["router_activity_state"] != "offline" {
		t.Fatal(overview)
	}
	if _, err := l.storage.Exec(`CREATE TRIGGER fail_direct_notice BEFORE INSERT ON collab_event
		WHEN NEW.kind='worker_message_notice' BEGIN SELECT RAISE(ABORT, 'injected notice failure'); END`); err != nil {
		t.Fatal(err)
	}
	a := l.write(path, "user-a", "direct", body, 202)
	if !protocol.EqualJSON(a, l.write(path, "user-a", "direct", body, 202)) {
		t.Fatal("retry changed the accepted message")
	}
	l.write(path, "user-a", "direct", Object{"text": "different"}, 409)
	b := l.write("/workbench"+cooperative+"/messages", "user-a", "direct", body, 202)
	if a["work_id"] == b["work_id"] || !jsonx.Has(a, "delivery_id") || jsonx.Has(b, "delivery_id") {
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
			item["kind"] != "message" || item["delivery_state"] != "queued" || strings.Contains(jsonx.Str(item, "text"), l.worker) {
			t.Fatal("unexpected user response")
		}
		want[item["work_id"]] = item
		itemPath := target.path + "/inbox/" + jsonx.Str(item, "work_id")
		detail := jsonx.Obj(l.call("GET", itemPath, target.token, nil, 200), "data")
		if detail["sender_role"] != "user" || detail["text"] != message || detail["inbox_worker_id"] != target.id ||
			jsonx.Num(detail, "membership_epoch") < 1 {
			t.Fatal("unexpected worker inbox detail")
		}
		l.write(itemPath+"/ack", target.token, "read", Object{}, 200)
	}

	first, second := jsonx.Str(a, "work_id"), jsonx.Str(b, "work_id")
	controlledReply := controlled + "/messages/" + first + "/replies"
	coopReply := cooperative + "/messages/" + second + "/replies"
	private := Object{"text": "private answer"}
	l.write(controlledReply, l.router, "wrong-role", private, 403)
	l.write(controlledReply, token, "wrong-worker", private, 403)
	l.write(cooperative+"/messages/"+first+"/replies", token, "wrong-source", private, 403)
	l.write(controlledReply, "daemon-a", "wrong-session", Object{"text": "private answer", "session_id": "other", "membership_epoch": 1}, 403)
	l.write(controlledReply, "daemon-a", "wrong-epoch", Object{"text": "private answer", "session_id": "terminal", "membership_epoch": 2}, 403)
	controlledBody := Object{"text": "private answer", "session_id": "terminal", "membership_epoch": 1}
	accepted := l.write(controlledReply, "daemon-a", "direct-answer", controlledBody, 202)
	if accepted["item_id"] != first || !protocol.EqualJSON(accepted, l.write(controlledReply, "daemon-a", "direct-answer", controlledBody, 202)) {
		t.Fatal(accepted)
	}
	l.write(controlledReply, "daemon-a", "other-answer", controlledBody, 409)
	l.write(coopReply, token, "direct-answer-coop", private, 202)
	l.write(l.space+"/router/messages", token, "forward", Object{"item_id": second, "text": "forward"}, 403)
	for _, suffix := range []string{"/inbox", "/log"} {
		raw := string(protocol.JSONBytes(l.call("GET", l.space+suffix, l.router, nil, 200)))
		for _, secret := range []string{first, second, "private answer", "Check this credential", "worker_message_notice"} {
			if strings.Contains(raw, secret) {
				t.Fatalf("private Worker conversation exposed via %s", suffix)
			}
		}
	}
	replies := 0
	count := 0
	for _, raw := range jsonx.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items") {
		entry := raw.(Object)
		data := jsonx.Obj(entry, "data")
		if entry["kind"] == "worker_message_notice" || jsonx.Has(data, "source_work_id") || jsonx.Has(data, "sender_id") {
			t.Fatal("Router inbox data leaked to the workbench")
		}
		if entry["kind"] == "worker_reply" {
			replies++
			if want[data["item_id"]] == nil || want[data["item_id"]]["worker_id"] != data["worker_id"] || data["text"] != "private answer" {
				t.Fatal(data)
			}
			if data["item_id"] == first {
				quote := Object{"reply_to_cursor": entry["cursor"], "text": "quote"}
				l.write("/workbench"+l.space+"/messages", "user-a", "quote-private", quote, 409)
				l.write("/workbench"+cooperative+"/messages", "user-a", "quote-other", quote, 409)
				l.write(path, "user-a", "quote-same", quote, 202)
			}
		}
		if want[data["work_id"]] == nil {
			continue
		}
		count++
		if data["sender_role"] != "user" || data["delivery_state"] != "read" || strings.Contains(jsonx.Str(data, "text"), l.worker) {
			t.Fatal("unexpected workbench projection")
		}
		for _, key := range []string{"cwd", "session_id", "thread_id", "inbox_worker_id", "target_role"} {
			if jsonx.Has(data, key) {
				t.Fatalf("unexpected public field %s", key)
			}
		}
	}
	if count != 2 || replies != 2 {
		t.Fatalf("expected two workbench messages and two replies, got %d/%d", count, replies)
	}

	// Verify that detaching and detached members can no longer receive new sends.
	l.write(cooperative+"/detach", token, "leave", Object{}, 202)
	l.write("/workbench"+cooperative+"/messages", "user-a", "after-leave", Object{"text": "denied"}, 409)
	l.write(controlled+"/detach", l.worker, "leave", Object{}, 202)
	l.write(path, "user-a", "during-leave", Object{"text": "denied"}, 409)
	if _, err := l.storage.Exec(`UPDATE collab_space SET data=json_set(data,'$.state','finished') WHERE id=?`, spaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := l.storage.Exec(`UPDATE collab_worker SET data=json_set(data,'$.state','attached') WHERE id=?`, l.workerID); err != nil {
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
		hash := rules.Digest([]byte("proof-" + session))
		member := l.write(l.space+"/cooperative-registrations", "daemon-a", "register-"+session, Object{
			"session_id": session, "cwd": "/workspace/project", "display_name": session, "registration_hash": hash,
		}, 200)
		token := l.write("/tokens", "daemon-a", "issue-"+session, Object{
			"role": "worker", "attach_mode": "cooperative", "space_id": spaceID, "session_id": session,
			"membership_epoch": member["membership_epoch"], "registration_hash": hash,
		}, 200)
		return member, jsonx.Str(token, "token")
	}
	target, targetToken := register("cs_target")
	other, otherToken := register("cs_other")
	targetID := jsonx.Str(target, "worker_id")
	targetInbox := l.space + "/workers/" + targetID + "/inbox"
	otherInbox := l.space + "/workers/" + jsonx.Str(other, "worker_id") + "/inbox"
	controlledInbox := l.space + "/workers/" + l.workerID + "/inbox"

	for _, invalid := range []string{"missing-worker", foreign, "router-session", "owner"} {
		rejected := l.write("/workbench"+l.space+"/messages", "user-a", "mention-"+invalid, Object{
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
	if !protocol.EqualJSON(accepted, l.write(path, "user-a", "mention-request", body, 202)) {
		t.Fatal("mention replay changed the response")
	}
	wantMentions := []any{Object{"worker_id": targetID}, Object{"worker_id": l.workerID}}
	if !protocol.EqualJSON(accepted["mentions"], wantMentions) {
		t.Fatal(accepted)
	}
	messageID := jsonx.Str(accepted, "message_id")
	routerCopy := jsonx.Obj(l.call("GET", l.space+"/inbox/"+messageID, l.router, nil, 200), "data")
	if routerCopy["target_role"] != "router" || !protocol.EqualJSON(routerCopy["mentions"], wantMentions) {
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
		items := jsonx.List(page, "items")
		if len(items) != 1 {
			t.Fatal(page)
		}
		copy := jsonx.Obj(items[0].(Object), "data")
		if copy["mention_message_id"] != messageID || copy["text"] != body["text"] ||
			copy["inbox_worker_id"] != recipient.id || copy["membership_epoch"] != recipient.epoch ||
			copy["sender_role"] != "user" || jsonx.Has(copy, "mentions") {
			t.Fatal(copy)
		}
		workID := jsonx.Str(copy, "work_id")
		l.call("GET", recipient.path+"/"+workID, recipient.token, nil, 200)
		l.call("GET", otherInbox+"/"+workID, otherToken, nil, 403)
		l.call("GET", l.space+"/inbox/"+workID, l.router, nil, 403)
		l.call("GET", recipient.path+"/"+messageID, recipient.token, nil, 403)
	}
	if page := l.call("GET", otherInbox, otherToken, nil, 200); len(jsonx.List(page, "items")) != 0 {
		t.Fatal(page)
	}
	for _, reader := range []struct{ path, token string }{{"/workbench" + l.space + "/log", "user-a"}, {l.space + "/log", l.router}} {
		log := l.call("GET", reader.path, reader.token, nil, 200)
		var count int
		for _, item := range jsonx.List(log, "items") {
			entry := jsonx.Obj(item.(Object), "data")
			if entry["text"] == "must not be written" {
				t.Fatal(entry)
			}
			if entry["text"] == body["text"] {
				count++
				if entry["message_id"] != messageID || !protocol.EqualJSON(entry["mentions"], wantMentions) {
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
		work := jsonx.Str(data, "work_id")
		if _, err := l.storage.Exec("INSERT INTO collab_event(space_id,stream,seq,kind,data) VALUES(?,?,1,?,?)",
			space, "notice:"+work, data["kind"], string(protocol.JSONBytes(data))); err != nil {
			t.Fatal(err)
		}
		l.call("GET", workerPath+"/inbox/"+work, l.worker, nil, 403)
		l.write(workerPath+"/inbox/"+work+"/ack", l.worker, "ack-"+work, Object{}, 403)
	}
	message := l.write(workerPath+"/messages", l.router, "current-message", Object{"text": "New message"}, 202)
	inbox := l.call("GET", workerPath+"/inbox", l.worker, nil, 200)
	items := jsonx.List(inbox, "items")
	if len(items) != 1 || jsonx.Obj(items[0].(Object), "data")["work_id"] != message["work_id"] {
		t.Fatal(inbox)
	}
}

func TestRouterUnreadPagesContinueFromAcknowledgedCursor(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	path := l.space + "/inbox"
	var ids []string
	for i := range 51 {
		id := fmt.Sprintf("batch-%d", i)
		message := l.write("/workbench"+l.space+"/messages", "user-a", id, Object{"text": id}, 202)
		ids = append(ids, jsonx.Str(message, "message_id"))
	}
	var cursor int64
	for len(ids) != 0 {
		page := l.call("GET", path+"?view=unread", l.router, nil, 200)
		items := jsonx.List(page, "items")
		n := len(items)
		if n == 0 || n > 50 || n > len(ids) || page["has_more"] != (n < len(ids)) {
			t.Fatal("invalid page", page)
		}
		for i, raw := range items {
			entry := raw.(Object)
			if jsonx.Num(entry, "cursor") <= cursor || jsonx.Str(jsonx.Obj(entry, "data"), "work_id") != ids[i] {
				t.Fatal("unexpected message order", entry)
			}
			cursor = jsonx.Num(entry, "cursor")
		}
		l.write(path+"/"+ids[0]+"/ack", l.router, "page-"+ids[0], Object{"additional_items": ids[1:n]}, 200)
		ids = ids[n:]
		summary := l.call("GET", path+"?view=summary", l.router, nil, 200)
		if jsonx.Num(summary, "read_cursor") != cursor || jsonx.Num(summary, "unread_count") != int64(len(ids)) {
			t.Fatal("incorrect cursor after batch", summary)
		}
	}
}

func TestInboxCursorOnlyAdvancesAcrossConfirmedItems(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	path := l.space + "/inbox"
	send := func(id string) string {
		t.Helper()
		m := l.write("/workbench"+l.space+"/messages", "user-a", id, Object{"text": "private " + id}, 202)
		return jsonx.Str(m, "message_id")
	}
	first := send("first")
	foreign := l.write(l.space+"/workers/"+l.workerID+"/messages", l.router, "separate", Object{"text": "separate"}, 202)
	second := send("second")
	page := l.call("GET", path+"?view=unread", l.router, nil, 200)
	if len(jsonx.List(page, "items")) != 2 {
		t.Fatal(page)
	}
	third := send("third")
	summary := func(count, read int64) {
		t.Helper()
		got := l.call("GET", path+"/"+third+"?view=summary", l.router, nil, 200)
		if jsonx.Num(got, "unread_count") != count || jsonx.Num(got, "read_cursor") != read ||
			got["item_unread"] != true || strings.Contains(string(protocol.JSONBytes(got)), "private") {
			t.Fatal(got)
		}
	}
	summary(3, 0)
	l.write(path+"/"+first+"/ack", l.router, "bad-page", Object{"additional_items": []string{jsonx.Str(foreign, "work_id")}}, 403)
	summary(3, 0)
	l.write(path+"/"+second+"/ack", l.router, "ack-second", Object{}, 200)
	summary(2, 0)
	l.write(path+"/"+first+"/ack", l.router, "ack-first", Object{}, 200)
	summary(1, jsonx.Num(page, "cursor"))
	next := l.call("GET", path+"?view=unread", l.router, nil, 200)
	items := jsonx.List(next, "items")
	if len(items) != 1 || jsonx.Obj(items[0].(Object), "data")["work_id"] != third {
		t.Fatal(next)
	}
	fourth := send("fourth")
	l.write(path+"/"+third+"/ack", l.router, "confirm-page", Object{"additional_items": []string{fourth}}, 200)
	if got := l.call("GET", path+"?view=summary", l.router, nil, 200); jsonx.Num(got, "unread_count") != 0 || got["read_cursor"] != got["latest_cursor"] {
		t.Fatal(got)
	}
	l.call("GET", path+"?view=summary", l.worker, nil, 403)
	l.call("GET", path+"?view=unread&after=1", l.router, nil, 400)
}

func TestCollabRouterInboxScopesMessagesAndAcknowledgements(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	path := l.space + "/inbox"
	workerPath := l.space + "/workers/" + l.workerID
	question := l.legacyQuestion(l.workerID, "Worker question")
	message := l.write("/workbench"+l.space+"/messages", "user-a", "message", Object{"text": "User message"}, 202)
	decision := l.write(l.space+"/decisions", l.router, "decision", Object{"question": "Continue?"}, 202)
	reply := l.write("/workbench"+path+"/"+jsonx.Str(decision, "work_id")+"/replies", "user-a", "decision-reply", Object{"text": "Yes"}, 202)
	private := l.write(workerPath+"/messages", l.router, "worker-message", Object{"text": "Worker only"}, 202)
	entries := l.call("GET", path, l.router, nil, 200)
	items := jsonx.List(entries, "items")
	wantIDs := []any{question["work_id"], message["message_id"], reply["reply_id"]}
	if len(items) != len(wantIDs) || entries["has_more"] != false {
		t.Fatal(entries)
	}
	for i, value := range items {
		if jsonx.Obj(value.(Object), "data")["work_id"] != wantIDs[i] {
			t.Fatal(items)
		}
	}
	after := jsonx.Num(items[0].(Object), "cursor")
	if next := l.call("GET", fmt.Sprintf("%s?after=%d", path, after), l.router, nil, 200); len(jsonx.List(next, "items")) != 2 {
		t.Fatal(next)
	}
	questionPath := path + "/" + jsonx.Str(question, "work_id")
	l.call("GET", path, l.worker, nil, 403)
	l.call("GET", path, "user-a", nil, 403)
	l.call("GET", "/spaces/other/inbox", l.router, nil, 403)
	l.call("GET", workerPath+"/inbox", l.router, nil, 403)
	l.call("GET", path+"/"+jsonx.Str(private, "work_id"), l.router, nil, 403)
	l.call("GET", workerPath+"/inbox/"+jsonx.Str(question, "work_id"), l.worker, nil, 403)
	for _, request := range []string{"ack", "ack", "another-ack"} {
		if ack := l.write(questionPath+"/ack", l.router, request, Object{}, 200); ack["state"] != "read" {
			t.Fatal(ack)
		}
	}
	l.write(path+"/"+jsonx.Str(private, "work_id")+"/ack", l.router, "ack", Object{}, 403)
	entry := jsonx.Obj(l.call("GET", questionPath, l.router, nil, 200), "data")
	if entry["read"] != true || entry["text"] != "Worker question" {
		t.Fatal(entry)
	}
}

func TestCollabWorkbenchDeliveryReceiptsRetainMessageAndReplyBindings(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	wb := "/workbench" + l.space
	msg := l.write(wb+"/messages", "user-a", "message-delivery", Object{"text": "message"}, 202)
	question := l.legacyQuestion(l.workerID, "please answer")
	reply := l.write(wb+"/inbox/"+jsonx.Str(question, "work_id")+"/replies", "user-a", "reply-delivery", Object{"text": "answer"}, 202)
	work := l.call("GET", "/daemons/daemon-a/work", "daemon-a", nil, 200)
	targets := map[string]Object{}
	for _, row := range jsonx.List(work, "items") {
		item := row.(Object)
		targets[jsonx.Str(item, "work_id")] = item
	}
	if targets[jsonx.Str(msg, "message_id")]["target_role"] != "router" ||
		targets[jsonx.Str(reply, "reply_id")]["target_role"] != "worker" || targets[jsonx.Str(reply, "reply_id")]["worker_id"] != l.workerID {
		t.Fatal("incorrect work routing")
	}
	url := "/daemons/daemon-a/receipts"
	for _, record := range []Object{msg, reply} {
		key := jsonx.Str(record, "delivery_id")
		body := Object{"work_id": key, "delivery_state": "delivered", "receipt_id": "receipt-" + key, "session_id": "terminal"}
		if record["message_id"] != nil {
			body["session_id"], body["claim_id"] = "router-session", l.wakeClaim
		}
		l.write(url, "user-a", "user-cannot-issue", body, 403)
		l.write(url, "daemon-a", "record-"+key, body, 200)
		l.write(url, "daemon-a", "record-"+key, body, 200)
	}
	answer := l.write(l.space+"/messages/"+jsonx.Str(msg, "message_id")+"/replies", l.router, "router-answer", Object{"text": "done"}, 202)
	replyPath := l.space + "/messages/" + jsonx.Str(msg, "message_id") + "/replies"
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
	for _, row := range jsonx.List(l.call("GET", wb+"/log", "user-a", nil, 200), "items") {
		event := row.(Object)
		if event["kind"] == "delivery_receipt" {
			data := jsonx.Obj(event, "data")
			key := jsonx.Str(data, "delivery_id")
			if found[key] != nil {
				t.Fatal("duplicate receipt", key)
			}
			found[key] = data
		}
	}
	if len(found) != 2 || found[jsonx.Str(msg, "delivery_id")]["message_id"] != msg["message_id"] ||
		found[jsonx.Str(reply, "delivery_id")]["item_id"] != question["work_id"] {
		t.Fatal("missing associated receipt", found)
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
	if err := l.storage.QueryRow("SELECT storage_key FROM collab_message_attachment").Scan(&key); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, "attachment-") || filepath.Base(key) != key {
		t.Fatalf("invalid key %q", key)
	}
	if err := l.storage.QueryRow("SELECT bytes FROM collab_message_attachment").Scan(new([]byte)); err == nil {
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
	if replay := send("/workbench"+path, "user-a", metadata, 202, png); !protocol.EqualJSON(replay, message) {
		t.Fatal("retry changed message or image IDs")
	}
	assertOnlyImage()
	image := jsonx.List(message, "images")[0].(Object)
	if jsonx.Str(message, "text") != "" || jsonx.Str(image, "media_type") != "image/png" ||
		jsonx.Num(image, "size") != int64(len(png)) || jsonx.Str(image, "hash") != rules.Digest(png) || len(image) != 4 {
		t.Fatalf("unexpected metadata: %v", message)
	}
	updatedPNG := append(bytes.Clone(png), 0)
	send("/workbench"+path, "user-a", metadata, 409, updatedPNG)
	assertOnlyImage()

	// Fail after image rows were inserted, once before COMMIT and once at COMMIT.
	if _, err := l.storage.Exec(`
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
		send("/workbench"+path, "user-a", fmt.Sprintf(`{"request_id":%q}`, requestID), 503, png, png)
		assertOnlyImage()
	}
	send("/workbench"+path, "user-a", `{"request_id":"invalid-image","text":"caption"}`, 400, []byte("<svg></svg>"))
	send("/workbench"+path, "user-a", `{"request_id":"count"}`, 413, png, png, png, png, png)
	large := make([]byte, 4<<20)
	copy(large, png)
	send("/workbench"+path, "user-a", `{"request_id":"size"}`, 413, append(bytes.Clone(large), 0))
	send("/workbench"+path, "user-a", `{"request_id":"total"}`, 413, large, large, png)
	send(path+"/missing/replies", l.router, `{"request_id":"multipart-reply","text":"answer"}`, 400, png)
	send("/workbench"+l.space+"/inbox/missing/replies", "user-a", `{"request_id":"user-reply","text":"answer"}`, 400, png)
	l.write("/workbench"+path, "user-a", "empty", Object{"text": ""}, 400)

	suffix := "/" + jsonx.Str(message, "message_id") + "/images/" + jsonx.Str(image, "image_id")
	for _, tc := range []struct{ path, token string }{
		{path + suffix, "daemon-a"}, {"/workbench" + path + suffix, "user-a"},
	} {
		got := l.request("GET", collabURL+tc.path, tc.token, "", nil)
		l.expect(got, 200)
		if got.Header().Get("Content-Type") != "image/png" || !bytes.Equal(got.Body.Bytes(), png) ||
			got.Header().Get("X-Content-Type-Options") != "nosniff" || got.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Fatalf("incorrect binary response: %v", got.Header())
		}
	}
	l.expect(l.request("GET", collabURL+"/workbench"+path+suffix, "daemon-a", "", nil), 403)
	l.expect(l.request("GET", collabURL+"/workbench"+path+suffix, "user-b", "", nil), 403)
	for _, token := range []string{"user-a", "daemon-b", l.router, ""} {
		l.expect(l.request("GET", collabURL+path+suffix, token, "", nil), 403)
	}
	l.expect(l.request("GET", collabURL+"/workbench"+path+strings.Replace(suffix, jsonx.Str(message, "message_id"), "different-message", 1), "user-a", "", nil), 404)
	log := l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200)
	var found bool
	for _, value := range jsonx.List(log, "items") {
		data := jsonx.Obj(value.(Object), "data")
		if jsonx.Str(data, "message_id") == jsonx.Str(message, "message_id") {
			found = protocol.EqualJSON(data["images"], message["images"])
		}
	}
	if !found {
		t.Fatal("message image metadata missing from log")
	}
	var rows int
	if err := l.storage.QueryRow("SELECT count(*) FROM collab_message_attachment").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("unexpected stored image count %d: %v", rows, err)
	}
	if err := os.Remove(imagePath); err != nil {
		t.Fatal(err)
	}
	l.expect(l.request("GET", collabURL+"/workbench"+path+suffix, "user-a", "", nil), 503)
	for _, damaged := range [][]byte{updatedPNG, bytes.Repeat([]byte{'x'}, len(png))} {
		if err := os.WriteFile(imagePath, damaged, 0600); err != nil {
			t.Fatal(err)
		}
		l.expect(l.request("GET", collabURL+"/workbench"+path+suffix, "user-a", "", nil), 503)
	}
}

func TestCollabConversationMessages(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	space, workerID := l.space, l.workerID
	routerPath := space + "/router/messages"
	workerPath := space + "/workers/" + workerID
	subject := strings.TrimPrefix(space, "/spaces/")
	for _, token := range []string{"user-a", l.router} {
		l.write(routerPath, token, "wrong-role", Object{"text": "mail"}, 403)
	}
	l.write(workerPath+"/messages", l.worker, "wrong-role", Object{"text": "mail"}, 403)
	l.write(routerPath, l.worker, "worker-from", Object{"text": "mail", "from": subject}, 400)
	l.write(workerPath+"/messages", l.router, "forged-from", Object{"text": "mail", "from": workerID}, 403)
	firstBody := Object{"text": "Worker says hello"}
	first := l.write(routerPath, l.worker, "hello", firstBody, 202)
	if first["worker_id"] != workerID || first["sender_role"] != "worker" || first["kind"] != "message" ||
		first["delivery_state"] != "queued" || !protocol.EqualJSON(first, l.write(routerPath, l.worker, "hello", firstBody, 202)) {
		t.Fatal(first)
	}
	l.write(routerPath, l.worker, "hello", Object{"text": "changed"}, 409)
	firstID := jsonx.Str(first, "work_id")
	inboxItem := space + "/inbox/" + firstID
	if data := jsonx.Obj(l.call("GET", inboxItem, l.router, nil, 200), "data"); data["text"] != firstBody["text"] || data["target_role"] != "router" {
		t.Fatal(data)
	}
	l.write(inboxItem+"/ack", l.router, "read-letter", Object{}, 200)
	if data := jsonx.Obj(l.call("GET", inboxItem, l.router, nil, 200), "data"); data["read"] != true {
		t.Fatal(data)
	}
	direct := l.write(workerPath+"/messages", l.router, "router-direct", Object{"text": "Router says hello"}, 202)
	if direct["from"] != subject || direct["sender_role"] != "router" || direct["item_id"] != nil || direct["delivery_state"] != "queued" {
		t.Fatal(direct)
	}
	for _, request := range []string{"follow-up-1", "follow-up-2"} {
		body := Object{"text": request, "item_id": firstID, "from": subject}
		reply := l.write(workerPath+"/messages", l.router, request, body, 202)
		if reply["item_id"] != firstID || reply["from"] != subject || reply["work_id"] == firstID ||
			!protocol.EqualJSON(reply, l.write(workerPath+"/messages", l.router, request, body, 202)) {
			t.Fatal(reply)
		}
		inbox := workerPath + "/inbox/" + jsonx.Str(reply, "work_id")
		if data := jsonx.Obj(l.call("GET", inbox, l.worker, nil, 200), "data"); data["from"] != subject || data["item_id"] != firstID {
			t.Fatal(data)
		}
		l.write(inbox+"/ack", l.worker, "ack-"+request, Object{}, 200)
	}
	l.write(routerPath, l.worker, "worker-follow-up", Object{"text": "Thanks", "item_id": direct["work_id"]}, 202)
	pmo := l.write("/workbench"+space+"/messages", "user-a", "pmo-reference", Object{"text": "PMO"}, 202)
	user := l.write("/workbench"+workerPath+"/messages", "user-a", "user-reference", Object{"text": "User to Worker"}, 202)
	for _, item := range []any{"missing", pmo["message_id"], user["work_id"]} {
		l.write(routerPath, l.worker, "bad-reference", Object{"text": "mail", "item_id": item}, 403)
		l.write(workerPath+"/messages", l.router, "bad-reference", Object{"text": "mail", "item_id": item}, 403)
	}
	l.write("/workbench"+workerPath+"/messages", "user-a", "user-from", Object{"text": "mail", "from": subject}, 400)
	secondFields := Object{"role": "worker", "space_id": subject, "session_id": "second-worker", "cwd": "/workspace/project",
		"attach_proof_hash": rules.Digest([]byte("second-proof"))}
	second := jsonx.Str(l.write("/tokens", "daemon-a", "second-credential", secondFields, 200), "token")
	member := l.write(space+"/attachments", second, "second-attach", Object{"tool": "codex", "session_id": "second-worker", "cwd": "/workspace/project",
		"attach_proof": "second-proof", "capabilities": Object{"bind_existing": true, "input_busy": true, "exclusive_turn": true}}, 201)
	l.write(routerPath, second, "cross-worker", Object{"text": "mail", "item_id": direct["work_id"]}, 403)
	l.write(space+"/workers/"+jsonx.Str(member, "worker_id")+"/messages", l.router, "cross-worker", Object{"text": "mail", "item_id": firstID}, 403)
	for _, target := range []struct{ path, token string }{{"/daemons/daemon-a/work", "daemon-a"}, {"/workbench" + space + "/log", "user-a"}} {
		found := false
		for _, raw := range jsonx.List(l.call("GET", target.path, target.token, nil, 200), "items") {
			entry := raw.(Object)
			found = found || entry["work_id"] == firstID || jsonx.Obj(entry, "data")["work_id"] == firstID
		}
		if !found {
			t.Fatalf("Worker letter missing from %s", target.path)
		}
	}
}

func TestCollabWorkerMessageQueuesIdleRouterWake(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	l.write("/claims/"+l.wakeClaim+"/events", "daemon-a", "stop-router", Object{
		"seq": 2, "kind": "stopped", "evidence": Object{"verified": true, "session_id": "router-session", "claim_id": l.wakeClaim},
	}, 200)
	sent := l.write(l.space+"/router/messages", l.worker, "wake-for-mail", Object{"text": "Ready for review"}, 202)
	l.write(l.space+"/router/messages", l.worker, "another-letter", Object{"text": "Also check the log"}, 202)
	var wakeCount int
	var letterQueued bool
	for _, raw := range jsonx.List(l.call("GET", "/daemons/daemon-a/work", "daemon-a", nil, 200), "items") {
		entry := raw.(Object)
		if entry["kind"] == "wake" && entry["previous_claim_id"] == l.wakeClaim {
			wakeCount++
		}
		if entry["work_id"] == sent["work_id"] && entry["delivery_state"] == "queued" {
			letterQueued = true
		}
	}
	if wakeCount != 1 || !letterQueued {
		t.Fatalf("wake count %d, letter queued %v", wakeCount, letterQueued)
	}
}

func TestUserMessageMentionSpans(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	path := "/workbench" + l.space + "/messages"
	const text = "😀请@小明 和@小明"
	span := func(start, end any) Object {
		return Object{"worker_id": l.workerID, "start": start, "end": end}
	}
	first := span(2, 5)
	first["label"] = "@小明"
	for i, invalid := range [][]Object{
		{span(-1, 5)}, {span(2, 11)}, {span(2, 2)}, {span(5, 2)}, {span(2, 3)},
		{span(2.5, 5)}, {span(3, 6)}, {first, span(2, 5)}, {span(7, 10), first},
		{{"worker_id": l.workerID, "start": 2}},
		{{"worker_id": l.workerID, "start": 2, "end": 5, "label": "@别人"}},
		{first, {"worker_id": l.workerID}}, {{"worker_id": l.workerID}, first},
	} {
		l.write(path, "user-a", fmt.Sprintf("bad-span-%d", i), Object{"text": text, "mentions": invalid}, 400)
	}
	body := Object{"text": text, "mentions": []any{first, span(7, 10)}}
	accepted := l.write(path, "user-a", "spans", body, 202)
	if !protocol.EqualJSON(accepted["mentions"], body["mentions"]) ||
		!protocol.EqualJSON(accepted, l.write(path, "user-a", "spans", body, 202)) {
		t.Fatal(accepted)
	}
	router := jsonx.Obj(l.call("GET", l.space+"/inbox/"+jsonx.Str(accepted, "message_id"), l.router, nil, 200), "data")
	if !protocol.EqualJSON(router["mentions"], body["mentions"]) {
		t.Fatal(router)
	}
	page := l.call("GET", l.space+"/workers/"+l.workerID+"/inbox", l.worker, nil, 200)
	if len(jsonx.List(page, "items")) != 1 {
		t.Fatal(page)
	}
	log := l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200)
	for _, item := range jsonx.List(log, "items") {
		entry := jsonx.Obj(item.(Object), "data")
		if entry["message_id"] == accepted["message_id"] && protocol.EqualJSON(entry["mentions"], body["mentions"]) {
			return
		}
	}
	t.Fatal(log)
}

func TestRouterPostsIndependentWorkbenchUpdates(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	wb := "/workbench" + l.space
	path := l.space + "/user/messages"
	for _, token := range []string{"user-a", "daemon-a", l.worker} {
		l.write(path, token, "forged", Object{"text": "forged"}, 403)
	}
	l.write(path, l.router, "blank", Object{"text": "  "}, 400)
	l.write(path, l.router, "spoof", Object{"text": "x", "sender_role": "user"}, 400)
	l.write(path, l.router, "reference", Object{"text": "x", "item_id": "private"}, 400)
	msg := l.write(wb+"/messages", "user-a", "go", Object{"text": "delegate"}, 202)
	replyPath := l.space + "/messages/" + jsonx.Str(msg, "message_id") + "/replies"
	update := l.write(path, l.router, "progress", Object{"text": "starting"}, 202)
	l.write(replyPath, l.router, "ack", Object{"text": "dispatched"}, 202)
	answer := l.write(path, l.router, "result", Object{"text": "verified result"}, 202)
	if update["message_id"] == answer["message_id"] || !protocol.ValidID(answer["message_id"]) ||
		!protocol.EqualJSON(answer, l.write(path, l.router, "result", Object{"text": "verified result"}, 202)) {
		t.Fatal(update, answer)
	}
	l.write(path, l.router, "result", Object{"text": "different"}, 409)
	l.write(replyPath, l.router, "second", Object{"text": "duplicate"}, 409)
	for _, inbox := range []struct{ path, token string }{{l.space + "/inbox", l.router}, {l.space + "/workers/" + l.workerID + "/inbox", l.worker}} {
		if strings.Contains(string(protocol.JSONBytes(l.call("GET", inbox.path, inbox.token, nil, 200))), "router_message") {
			t.Fatal("update scheduled another turn")
		}
	}
	var cursor any
	var texts []string
	for _, entry := range jsonx.List(l.call("GET", wb+"/log", "user-a", nil, 200), "items") {
		row := entry.(Object)
		if row["kind"] != "router_message" {
			continue
		}
		data := jsonx.Obj(row, "data")
		if data["sender_role"] != "router" || jsonx.Has(data, "item_id") || jsonx.Has(data, "delivery_id") {
			t.Fatal(data)
		}
		texts = append(texts, jsonx.Str(data, "text"))
		if data["message_id"] == answer["message_id"] {
			cursor = row["cursor"]
		}
	}
	if strings.Join(texts, ",") != "starting,verified result" || cursor == nil {
		t.Fatal(texts, cursor)
	}
	followup := l.write(wb+"/messages", "user-a", "more", Object{"text": "explain", "reply_to_cursor": cursor}, 202)
	if jsonx.Obj(followup, "reply_to")["text"] != "verified result" {
		t.Fatal(followup)
	}
	previous := l.router
	l.setupSpace("-another")
	l.write(l.space+"/user/messages", previous, "cross-space", Object{"text": "other project"}, 403)
}
