package server

import (
	"errors"
	"strings"
	"testing"
)

func TestFeishuProjectSettingsAndDelivery(t *testing.T) {
	l := newCollabL1(t)
	l.opts.FeishuBots = []FeishuBot{{ID: "cli_bot", Name: "测试机器人", Owner: "owner"},
		{ID: "cli_other", Name: "其他人的机器人", Owner: "other"}}
	l.reopen()
	l.setup()
	path := l.space + "/im"
	workbench := "/workbench" + path
	view := l.call("GET", workbench, "user-a", nil, 200)
	if view["binding"] != nil || len(list(view, "bots")) != 1 || str(list(view, "bots")[0].(Object), "id") != "cli_bot" {
		t.Fatal(view)
	}
	l.call("GET", path, "user-b", nil, 403)
	l.write(path, l.router, "router-im", Object{"provider": "none"}, 403)
	settings := Object{"provider": "feishu", "bot_id": "cli_bot", "chat_id": "oc_group", "allowed_senders": Object{"ou_sender": "林乔"}}
	settings["app_secret"] = "fixture-secret"
	l.write(workbench, "user-a", "bad-im", settings, 400)
	delete(settings, "app_secret")
	settings["bot_id"] = "cli_other"
	l.write(workbench, "user-a", "other-im", settings, 403)
	settings["bot_id"] = "cli_bot"
	bound := l.write(workbench, "user-a", "bind-im", settings, 200)
	if !same(bound, l.write(workbench, "user-a", "bind-im", settings, 200)) || obj(bound, "binding")["chat_id"] != "oc_group" {
		t.Fatal(bound)
	}
	ctx := t.Context()
	bindings, err := l.app.FeishuBindings(ctx)
	if err != nil || len(bindings) != 1 || bindings[0].Revision == "" {
		t.Fatalf("bindings = %v (%v)", bindings, err)
	}
	b := bindings[0]
	if b.SpaceID != strings.TrimPrefix(l.space, "/spaces/") {
		t.Fatal(b)
	}
	origin := Object{"channel": "feishu", "chat_type": "group", "chat_id": "oc_group", "message_id": "om_one", "sender_open_id": "ou_other"}
	input := Object{"origin": origin, "request_id": "event-1", "text": "请看这个消息"}
	if _, err := l.app.SubmitFeishuMessage(ctx, b, jsonBytes(input)); !errors.Is(err, ErrFeishuMessageRejected) {
		t.Fatalf("accepted an unauthorized sender: %v", err)
	}
	origin["sender_open_id"] = "ou_sender"
	messageID, err := l.app.SubmitFeishuMessage(ctx, b, jsonBytes(input))
	if err != nil || messageID == "" {
		t.Fatal(messageID, err)
	}
	if rebound, err := l.app.SubmitFeishuMessage(ctx, b, jsonBytes(input)); err != nil || rebound != messageID {
		t.Fatalf("replayed submission = %q (%v)", rebound, err)
	}
	l.write(l.space+"/messages/"+messageID+"/replies", l.router, "reply-feishu", Object{"text": "处理完毕"}, 202)
	if replyLog, err := l.app.FeishuReplyLog(ctx, b, 0, 100); err != nil || !strings.Contains(string(replyLog), "处理完毕") {
		t.Fatalf("reply log = %s (%v)", replyLog, err)
	}

	worker := str(l.write("/tokens", "daemon-a", "im-create-second", Object{"role": "worker", "session_id": "second-session",
		"create_request": "create-second", "cwd": "/workspace/project", "scope": l.scope}, 200), "token")
	second := str(l.write("/spaces", worker, "create-second", Object{"goal": "second", "scope": l.scope}, 201), "space_id")
	l.write("/spaces/"+second+"/im", "user-a", "duplicate", settings, 409)
	l.reopen()
	if !same(bound, l.call("GET", workbench, "user-a", nil, 200)) {
		t.Fatal("binding did not survive a Server restart")
	}
	if disabled := l.write(workbench, "user-a", "disable-im", Object{"provider": "none"}, 200); disabled["binding"] != nil {
		t.Fatal(disabled)
	}
	if active, err := l.app.FeishuBindingActive(ctx, b); active || err != nil {
		t.Fatal(active, err)
	}
	if _, err := l.app.FeishuReplyLog(ctx, b, 0, 8); !errors.Is(err, ErrFeishuBindingInactive) {
		t.Fatalf("read replies after disabling old binding: %v", err)
	}
	l.write("/spaces/"+second+"/im", "user-a", "after-disable", settings, 200)
	l.write("/spaces/"+second+"/delete", "user-a", "delete-bound", Object{}, 200)
	if bindings, err := l.app.FeishuBindings(ctx); err != nil || len(bindings) != 0 {
		t.Fatal(bindings, err)
	}
}
