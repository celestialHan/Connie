package feishuim

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"connie/server"
	"connie/server/pkg/log"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

type managedSubmission struct{ space, chat string }

type managedFixture struct{ submitted chan managedSubmission }

func (managedFixture) FeishuBindings(context.Context) ([]server.FeishuBinding, error) {
	return nil, nil
}
func (managedFixture) FeishuBindingActive(context.Context, server.FeishuBinding) (bool, error) {
	return true, nil
}
func (f managedFixture) SubmitFeishuMessage(_ context.Context, b server.FeishuBinding, payload json.RawMessage) (string, error) {
	var in message
	if err := json.Unmarshal(payload, &in); err != nil {
		return "", err
	}
	f.submitted <- managedSubmission{b.SpaceID, in.Origin.ChatID}
	return b.SpaceID + "-message", nil
}
func (managedFixture) FeishuReplyLog(context.Context, server.FeishuBinding, int64, int) (json.RawMessage, error) {
	return json.RawMessage(`{"items":[]}`), nil
}

func TestManagedFeishuSharesBotAndRoutesByProject(t *testing.T) {
	ctx := t.Context()
	store, err := openJournal(journalPath(t), "")
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	fixture := managedFixture{make(chan managedSubmission, 4)}
	profile := BotProfile{AppID: testConfig.AppID, TenantKey: testConfig.TenantKey, BotOpenID: testConfig.BotOpenID}
	m := manager{source: fixture, store: store, logger: log.NewJSONLogger(io.Discard),
		profiles: map[string]BotProfile{profile.AppID: profile}, bots: map[string]botRun{}, projects: map[string]projectRun{}}
	var receive func(context.Context, *larkim.P2MessageReceiveV1) error
	var connections int
	m.connect = func(_ BotProfile, deliver func(context.Context, *larkim.P2MessageReceiveV1) error) (*feishuClient, func(context.Context) error) {
		connections++
		receive = deliver
		return &feishuClient{}, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	}
	defer m.reconcile(ctx, nil)
	a := server.FeishuBinding{SpaceID: "a", Revision: "rev-a", BotID: profile.AppID, ChatID: "oc_a", ChatName: "群 A",
		AllowedSenders: testConfig.AllowedSenders, DisableReactions: true}
	b := a
	b.SpaceID, b.Revision, b.ChatID = "b", "rev-b", "oc_b"
	m.reconcile(ctx, []server.FeishuBinding{a, b})
	if connections != 1 || len(m.projects) != 2 {
		t.Fatalf("connections=%d projects=%d", connections, len(m.projects))
	}
	deliver := func(chat, id string) {
		t.Helper()
		event := decodeEvent(t, strings.NewReplacer("oc_group", chat, "om_request", id).Replace(exampleEvent))
		event.Event.Message.ParentId = nil
		if err := receive(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	want := map[managedSubmission]bool{{"a", "oc_a"}: true, {"b", "oc_b"}: true}
	deliver("oc_a", "om_a")
	deliver("oc_b", "om_b")
	deliver("oc_unrelated", "om_other")
	for range 2 {
		select {
		case input := <-fixture.submitted:
			if !want[input] {
				t.Fatalf("unexpected delivery: %+v", input)
			}
			delete(want, input)
		case <-time.After(2 * time.Second):
			t.Fatalf("missing deliveries: %v", want)
		}
	}
	current := m.projects[b.SpaceID].bridge
	b.Revision, b.ChatID = "rev-b2", "oc_c"
	m.reconcile(ctx, []server.FeishuBinding{b})
	if len(m.projects) != 1 || m.projects[b.SpaceID].bridge == current || connections != 1 {
		t.Fatal("rebinding should replace the project route and keep the bot connection")
	}
	deliver("oc_a", "om_removed")
	deliver("oc_b", "om_old")
	deliver("oc_c", "om_new")
	select {
	case input := <-fixture.submitted:
		if input != (managedSubmission{"b", "oc_c"}) {
			t.Fatal(input)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing delivery after rebinding")
	}
}
