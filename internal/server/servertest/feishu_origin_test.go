package servertest

import (
	"fmt"
	"testing"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
)

func TestFeishuOriginSurvivesMessageDelivery(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	origin := Object{
		"channel": "feishu", "chat_id": "oc_group", "chat_type": "group", "message_id": "om_message",
		"sender_open_id": "ou_author", "thread_id": "omt_thread", "parent_id": "om_reference",
		"mentions": []any{Object{"key": "@_user_1", "open_id": "ou_bob"}},
		"quote":    Object{"message_id": "om_reference", "status": "available", "text_excerpt": "告警内容"},
	}
	path := l.space + "/messages"
	input := Object{"text": "请看这个告警", "origin": origin}
	l.write("/workbench"+path, "user-b", "feishu", input, 403)
	accepted := l.write("/workbench"+path, "user-a", "feishu", input, 202)
	if replay := l.write("/workbench"+path, "user-a", "feishu", input, 202); !protocol.EqualJSON(accepted, replay) {
		t.Fatal("same Feishu request must replay the original message")
	}
	jsonx.Obj(input, "origin")["sender_display_name"] = "不同的名字"
	l.write("/workbench"+path, "user-a", "feishu", input, 409)
	delete(origin, "sender_display_name")
	l.write("/workbench"+path, "user-a", "bad-origin", Object{"text": "x", "origin": Object{"channel": "feishu"}}, 400)
	work := l.call("GET", "/daemons/daemon-a/work?after=0", "daemon-a", nil, 200)
	found := false
	for _, raw := range jsonx.List(work, "items") {
		item := raw.(Object)
		if item["work_id"] == accepted["message_id"] {
			found = protocol.EqualJSON(item["origin"], origin) && item["text"] == input["text"]
		}
	}
	if !found {
		t.Fatal("Feishu origin and text did not reach the Daemon work item")
	}
	inbox := l.call("GET", l.space+"/inbox/"+jsonx.Str(accepted, "message_id"), l.router, nil, 200)
	detail := jsonx.Obj(inbox, "data")
	if !protocol.EqualJSON(detail["origin"], origin) || detail["text"] != input["text"] {
		t.Fatal("Feishu origin and text did not reach the Router inbox")
	}
	log := l.space + "/log"
	first := jsonx.List(l.call("GET", "/workbench"+log+"?limit=1", "user-a", nil, 200), "items")
	if len(first) != 1 {
		t.Fatal(first)
	}
	cursor := first[0].(Object)["cursor"]
	for _, reader := range []struct{ path, token string }{{"/workbench" + log, "user-a"}, {log, l.router}} {
		page := jsonx.List(l.call("GET", fmt.Sprintf("%s?after=%v&limit=1", reader.path, cursor), reader.token, nil, 200), "items")
		if len(page) != 1 || page[0].(Object)["cursor"] == cursor {
			t.Fatal(page)
		}
	}
	l.call("GET", "/workbench"+log+"?limit=101", "user-a", nil, 400)
	l.call("GET", "/workbench"+log+"?limit=1&limit=2", "user-a", nil, 400)

	reply := fmt.Sprintf("%s/%s/replies", path, accepted["message_id"])
	l.write(reply, "user-a", "cancelled-feishu", Object{"outcome": "cancelled"}, 403)
	l.write(reply, l.router, "mixed-feishu", Object{"outcome": "cancelled", "text": "reply"}, 400)
	l.write(reply, l.router, "cancelled-feishu", Object{"outcome": "cancelled"}, 202)
	l.write(reply, l.router, "late-feishu", Object{"text": "late reply"}, 409)
	plain := l.write("/workbench"+path, "user-a", "plain", Object{"text": "workbench input"}, 202)
	plainReply := fmt.Sprintf("%s/%s/replies", path, plain["message_id"])
	l.write(plainReply, l.router, "closed-plain", Object{"outcome": "no_answer"}, 202)
	l.write(plainReply, l.router, "late-plain", Object{"text": "late reply"}, 409)
	outcomes := map[string]string{}
	for _, raw := range jsonx.List(l.call("GET", "/workbench"+log, "user-a", nil, 200), "items") {
		item := raw.(Object)
		data := jsonx.Obj(item, "data")
		if item["kind"] == "message" && data["message_id"] == accepted["message_id"] &&
			(data["origin_channel"] != "feishu" || jsonx.Has(data, "origin")) {
			t.Fatal("user log did not project the IM channel independently from its private context")
		}
		if item["kind"] == "router_reply_closed" {
			outcomes[jsonx.Str(data, "item_id")] = jsonx.Str(data, "outcome")
		}
	}
	if outcomes[jsonx.Str(accepted, "message_id")] != "cancelled" || outcomes[jsonx.Str(plain, "message_id")] != "no_answer" {
		t.Fatal("Router outcomes did not reach the user log", outcomes)
	}
}
