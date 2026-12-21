package servertest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/model"
)

type fixtureIMProvider struct {
	channel string
	bots    []model.IMBot
}

func (p fixtureIMProvider) Channel() model.IMChannel {
	return model.IMChannel{ID: p.channel, Name: p.channel}
}
func (p fixtureIMProvider) Bots() []model.IMBot                          { return p.bots }
func (fixtureIMProvider) ValidateBinding(binding model.IMBinding) error  { return nil }
func (fixtureIMProvider) Run(ctx context.Context, source model.IMSource) {}

func TestIMProjectSettingsAndDelivery(t *testing.T) {
	l := newCollabL1(t)
	l.opts.IMProviders = []model.IMProvider{
		fixtureIMProvider{"feishu", []model.IMBot{{ID: "cli_bot", Name: "测试机器人", Owner: "owner"},
			{ID: "cli_other", Name: "其他人的机器人", Owner: "other"}}},
		fixtureIMProvider{"test_chat", []model.IMBot{{ID: "cli_bot", Name: "测试渠道机器人", Owner: "owner"}}},
	}
	l.reopen()
	l.setup()
	workbench := "/workbench" + l.space + "/im"
	view := l.call("GET", workbench, "user-a", nil, 200)
	if view["binding"] != nil || len(jsonx.List(view, "channels")) != 2 || len(jsonx.List(view, "bots")) != 2 ||
		jsonx.Str(jsonx.List(view, "bots")[0].(Object), "id") != "cli_bot" {
		t.Fatal(view)
	}
	l.call("GET", workbench, "user-b", nil, 403)
	l.write(workbench, l.router, "router-im", Object{"provider": "none"}, 403)
	settings := Object{"provider": "feishu", "bot_id": "cli_bot", "chat_id": "oc_group", "allowed_senders": Object{"ou_sender": "林乔"}}
	settings["app_secret"] = "fixture-secret"
	l.write(workbench, "user-a", "bad-im", settings, 400)
	delete(settings, "app_secret")
	settings["bot_id"] = "cli_other"
	l.write(workbench, "user-a", "other-im", settings, 403)
	settings["bot_id"] = "cli_bot"
	bound := l.write(workbench, "user-a", "bind-im", settings, 200)
	if !protocol.EqualJSON(bound, l.write(workbench, "user-a", "bind-im", settings, 200)) || jsonx.Obj(bound, "binding")["chat_id"] != "oc_group" {
		t.Fatal(bound)
	}
	ctx := t.Context()
	bindings, err := l.app.IMBindings(ctx, "feishu")
	if err != nil || len(bindings) != 1 || bindings[0].Revision == "" {
		t.Fatalf("bindings = %v (%v)", bindings, err)
	}
	b := bindings[0]
	if b.SpaceID != strings.TrimPrefix(l.space, "/spaces/") {
		t.Fatal(b)
	}
	origin := Object{"channel": "feishu", "chat_type": "group", "chat_id": "oc_group", "message_id": "om_one", "sender_open_id": "ou_other"}
	input := Object{"origin": origin, "request_id": "event-1", "text": "请看这个消息"}
	if _, err := l.app.SubmitIMMessage(ctx, b, protocol.JSONBytes(input)); !errors.Is(err, model.ErrIMMessageRejected) {
		t.Fatalf("accepted an unauthorized sender: %v", err)
	}
	origin["sender_open_id"] = "ou_sender"
	messageID, err := l.app.SubmitIMMessage(ctx, b, protocol.JSONBytes(input))
	if err != nil || messageID == "" {
		t.Fatal(messageID, err)
	}
	if rebound, err := l.app.SubmitIMMessage(ctx, b, protocol.JSONBytes(input)); err != nil || rebound != messageID {
		t.Fatalf("replayed submission = %q (%v)", rebound, err)
	}
	l.write(l.space+"/messages/"+messageID+"/replies", l.router, "reply-feishu", Object{"text": "处理完毕"}, 202)
	if replyLog, err := l.app.IMReplyLog(ctx, b, 0, 100); err != nil || !strings.Contains(string(protocol.JSONBytes(replyLog)), "处理完毕") {
		t.Fatalf("reply log = %v (%v)", replyLog, err)
	}
	origin["channel"] = "test_chat"
	if _, err := l.app.SubmitIMMessage(ctx, b, protocol.JSONBytes(input)); !errors.Is(err, model.ErrIMMessageRejected) {
		t.Fatalf("accepted a different provider's message: %v", err)
	}

	worker := jsonx.Str(l.write("/tokens", "daemon-a", "im-create-second", Object{"role": "worker", "session_id": "second-session",
		"create_request": "create-second", "cwd": "/workspace/project", "scope": l.scope}, 200), "token")
	second := jsonx.Str(l.write("/spaces", worker, "create-second", Object{"name": "second", "scope": l.scope}, 201), "space_id")
	l.write("/workbench/spaces/"+second+"/im", "user-a", "duplicate", settings, 409)
	l.write("/workbench/spaces/"+second+"/im", "user-a", "same-ids-other-provider", Object{"provider": "test_chat", "bot_id": "cli_bot",
		"chat_id": "oc_group", "allowed_senders": Object{"user:42": "其他渠道成员"}}, 200)
	other, err := l.app.IMBindings(ctx, "test_chat")
	if err != nil || len(other) != 1 || other[0].SpaceID != second {
		t.Fatalf("second provider bindings = %v (%v)", other, err)
	}
	otherMessage := Object{"request_id": "other-event", "text": "来自第二个渠道", "origin": Object{
		"channel": "test_chat", "chat_type": "group", "chat_id": "oc_group", "message_id": "event:1", "sender_id": "user:42"}}
	if messageID, err := l.app.SubmitIMMessage(ctx, other[0], protocol.JSONBytes(otherMessage)); err != nil || messageID == "" {
		t.Fatalf("second provider submission = %q (%v)", messageID, err)
	}
	if disabled := l.write(workbench, "user-a", "disable-im", Object{"provider": "none"}, 200); disabled["binding"] != nil {
		t.Fatal(disabled)
	}
	if active, err := l.app.IMBindingActive(ctx, b); active || err != nil {
		t.Fatal(active, err)
	}
	if _, err := l.app.IMReplyLog(ctx, b, 0, 8); !errors.Is(err, model.ErrIMBindingInactive) {
		t.Fatalf("read replies after disabling old binding: %v", err)
	}
	changed := l.write(workbench, "user-a", "change-channel", Object{"provider": "test_chat", "bot_id": "cli_bot",
		"chat_id": "chat:router", "allowed_senders": Object{"user:42": "其他渠道成员"}}, 200)
	testBindings, err := l.app.IMBindings(ctx, "test_chat")
	if err != nil || len(testBindings) != 2 {
		t.Fatalf("test channel bindings = %v (%v)", testBindings, err)
	}
	for _, testBinding := range testBindings {
		if testBinding.SpaceID != b.SpaceID {
			continue
		}
		jsonx.Obj(otherMessage, "origin")["chat_id"] = testBinding.ChatID
		id, err := l.app.SubmitIMMessage(ctx, testBinding, protocol.JSONBytes(otherMessage))
		if err != nil || id == "" {
			t.Fatalf("second provider submission to Router = %q (%v)", id, err)
		}
		l.write(l.space+"/messages/"+id+"/replies", l.router, "cancel-second-provider", Object{"outcome": "cancelled"}, 202)
		log, err := l.app.IMReplyLog(ctx, testBinding, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, event := range log {
			if event.Kind == "router_reply_closed" && event.Data.ItemID == id && event.Data.Outcome == "cancelled" {
				found = true
			}
		}
		if !found {
			t.Fatal("second provider did not receive the Router terminal outcome")
		}
	}
	l.write("/workbench/spaces/"+second+"/im", "user-a", "after-disable", settings, 200)
	l.write("/workbench/spaces/"+second+"/delete", "user-a", "delete-bound", Object{}, 200)
	if bindings, err := l.app.IMBindings(ctx, "feishu"); err != nil || len(bindings) != 0 {
		t.Fatal(bindings, err)
	}
	l.reopen()
	if !protocol.EqualJSON(changed, l.call("GET", workbench, "user-a", nil, 200)) {
		t.Fatal("binding did not survive a Server restart")
	}
}

func TestIMMigratesExistingBinding(t *testing.T) {
	l := newCollabL1(t)
	l.opts.IMProviders = []model.IMProvider{fixtureIMProvider{"feishu", []model.IMBot{{ID: "cli_bot", Name: "机器人", Owner: "owner"}}}}
	l.reopen()
	l.setup()
	ctx := t.Context()
	if _, err := l.storage.ExecContext(ctx, `DROP TABLE collab_space_im;
CREATE TABLE collab_space_im(
 space_id TEXT PRIMARY KEY REFERENCES collab_space(id), bot_id TEXT NOT NULL, chat_id TEXT NOT NULL,
 revision TEXT NOT NULL, data TEXT NOT NULL, UNIQUE(bot_id,chat_id)
) STRICT`); err != nil {
		t.Fatal(err)
	}
	space := strings.TrimPrefix(l.space, "/spaces/")
	legacy := Object{"provider": "feishu", "bot_id": "cli_bot", "chat_id": "oc_group", "chat_name": "历史群",
		"allowed_senders": Object{"ou_sender": "林乔"}, "disable_reactions": true}
	if _, err := l.storage.ExecContext(ctx, `INSERT INTO collab_space_im VALUES(?,?,?,?,?)`,
		space, "cli_bot", "oc_group", "legacy-revision", string(protocol.JSONBytes(legacy))); err != nil {
		t.Fatal(err)
	}
	l.reopen()
	bindings, err := l.app.IMBindings(ctx, "feishu")
	if err != nil || len(bindings) != 1 || bindings[0].Revision != "legacy-revision" || bindings[0].SpaceID != space {
		t.Fatalf("migrated bindings = %v (%v)", bindings, err)
	}
	view := l.call("GET", "/workbench"+l.space+"/im", "user-a", nil, 200)
	if !protocol.EqualJSON(view["binding"], legacy) {
		t.Fatalf("migrated settings = %v", view)
	}
	if active, err := l.app.IMBindingActive(ctx, bindings[0]); err != nil || !active {
		t.Fatalf("migrated binding active = %t (%v)", active, err)
	}
}
