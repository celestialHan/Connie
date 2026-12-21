package feishuim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"connie/internal/infra/slogx"
	imservice "connie/internal/server/service/im"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

var testConfig = Config{
	AppID: "cli_demo", TenantKey: "tenant", BotOpenID: "ou_bot", ChatID: "oc_group", SpaceID: "space",
	AllowedSenders: map[string]string{"ou_author": "林乔"},
}

const exampleEvent = `{"schema":"2.0","header":{"app_id":"cli_demo","tenant_key":"tenant"},"event":{
 "sender":{"sender_id":{"open_id":"ou_author"},"sender_type":"user","tenant_key":"tenant"},
 "message":{"message_id":"om_request","chat_id":"oc_group","chat_type":"group","message_type":"text",
 "thread_id":"omt_thread","root_id":"om_root","parent_id":"om_alert","create_time":"1796112000000",
 "content":"{\"text\":\"@_user_1 看下这个告警，问问 @_user_2\"}","mentions":[
 {"key":"@_user_1","id":{"open_id":"ou_bot"},"name":"Connie"},
 {"key":"@_user_2","id":{"open_id":"ou_colleague"},"name":"小王"}]}}}`

func decodeEvent(t *testing.T, raw string) *larkim.P2MessageReceiveV1 {
	t.Helper()
	var event larkim.P2MessageReceiveV1
	if err := json.Unmarshal([]byte(raw), &event); err != nil {
		t.Fatal(err)
	}
	return &event
}

func TestFeishuAdmission(t *testing.T) {
	accepted, ok := fromEvent(testConfig, decodeEvent(t, exampleEvent))
	if !ok || accepted.Origin.ThreadID != "omt_thread" || accepted.Origin.ParentID != "om_alert" ||
		len(accepted.Origin.Mentions) != 2 || accepted.Origin.Mentions[1].ID != "ou_colleague" {
		t.Fatalf("unexpected normalized event: %+v", accepted)
	}
	for _, tc := range []struct{ old, new string }{
		{`"app_id":"cli_demo"`, `"app_id":"cli_other"`},
		{`"tenant_key":"tenant"`, `"tenant_key":"other"`},
		{`"chat_id":"oc_group"`, `"chat_id":"oc_elsewhere"`},
		{`"open_id":"ou_author"`, `"open_id":"ou_unauthorized"`},
		{`"sender_type":"user"`, `"sender_type":"bot"`},
		{`"message_type":"text"`, `"message_type":"file"`},
		{`"open_id":"ou_bot"`, `"open_id":"ou_other_bot"`},
	} {
		event := decodeEvent(t, strings.Replace(exampleEvent, tc.old, tc.new, 1))
		if _, accepted := fromEvent(testConfig, event); accepted {
			t.Errorf("accepted %s", tc.new)
		}
	}
}

type fakeConnie struct {
	requests   []json.RawMessage
	loseSubmit bool
	logs       int
	events     []logEntry
}

func (f *fakeConnie) submit(ctx context.Context, request json.RawMessage) (string, error) {
	f.requests = append(f.requests, slices.Clone(request))
	if f.loseSubmit && len(f.requests) == 1 {
		return "", errors.New("lost Connie response")
	}
	return "connie-message", nil
}

func (f *fakeConnie) log(ctx context.Context, cursor int64) ([]logEntry, error) {
	f.logs++
	var result []logEntry
	for _, event := range f.events {
		if event.Cursor > cursor {
			result = append(result, event)
		}
	}
	return result, nil
}

type fakeFeishu struct {
	name          string
	firstReplyErr error
	failReactions bool
	operations    []string
	replies       []postedReply
}

type postedReply struct {
	target origin
	text   string
	uuid   string
}

func (f *fakeFeishu) chatName(ctx context.Context, chatID string) string { return f.name }

func (f *fakeFeishu) userName(ctx context.Context, openID string) string { return "查到的人名" }

func (f *fakeFeishu) quoted(ctx context.Context, chatID, id string) quote {
	f.operations = append(f.operations, "quote:"+id)
	return quote{MessageID: id, Status: "available", TextExcerpt: "支付错误率升高"}
}

func (f *fakeFeishu) reply(ctx context.Context, target origin, text, uuid string) (string, error) {
	f.operations = append(f.operations, "reply")
	f.replies = append(f.replies, postedReply{target, text, uuid})
	if len(f.replies) == 1 && f.firstReplyErr != nil {
		return "", f.firstReplyErr
	}
	return "om_posted", nil
}

func (f *fakeFeishu) addReaction(ctx context.Context, id, emoji string) (string, error) {
	f.operations = append(f.operations, emoji+":"+id)
	if f.failReactions {
		return "", errors.New("reaction unavailable")
	}
	return "reaction-" + emoji, nil
}

func (f *fakeFeishu) removeReaction(ctx context.Context, id, reaction string) error {
	f.operations = append(f.operations, "remove:"+reaction+":"+id)
	return nil
}

func journalPath(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "feishu.db")
}

func newTestBridge(t *testing.T, path string, connie *fakeConnie, feishu *fakeFeishu) *bridge {
	t.Helper()
	store, err := imservice.OpenJournal(path, "binding")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return &bridge{config: testConfig, journal: store, connie: connie, feishu: feishu, wake: make(chan struct{}, 1),
		logger: slogx.NewJSONLogger(io.Discard)}
}

func replyEvent(cursor int64, item, id, text string) (event logEntry) {
	event.Cursor, event.Kind = cursor, "reply"
	event.Data.ItemID, event.Data.ReplyID, event.Data.Text = item, id, text
	return event
}

func TestBridgeRecoversReplyAndReactionAcrossRestarts(t *testing.T) {
	ctx := t.Context()
	path := journalPath(t)
	c := &fakeConnie{loseSubmit: true, events: []logEntry{
		replyEvent(1, "workbench-message", "reply-other", "private workbench answer"),
		replyEvent(2, "connie-message", "reply-one", "已定位告警"),
	}}
	f := &fakeFeishu{name: "原群名", firstReplyErr: errors.New("lost Feishu response")}
	b := newTestBridge(t, path, c, f)
	event := decodeEvent(t, exampleEvent)
	for range 2 {
		if err := b.receive(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	b.cycle(ctx, now)
	if c.logs != 0 || len(c.requests) != 1 || len(f.replies) != 0 {
		t.Fatal("a reply cursor advanced without a confirmed Connie message mapping")
	}
	if err := b.journal.Close(); err != nil {
		t.Fatal(err)
	}
	f.name = "新群名"
	b = newTestBridge(t, path, c, f)
	b.cycle(ctx, now.Add(10*time.Second))
	if len(c.requests) != 2 || string(c.requests[0]) != string(c.requests[1]) || len(f.replies) != 1 {
		t.Fatalf("frozen submit or first send missing: %d requests, %d sends", len(c.requests), len(f.replies))
	}
	var submitted message
	if err := json.Unmarshal(c.requests[1], &submitted); err != nil || submitted.Origin.ChatName != "原群名" ||
		submitted.Origin.SenderDisplayName != "林乔" || submitted.Origin.Quote == nil || submitted.Origin.Quote.TextExcerpt == "" {
		t.Fatalf("missing Feishu context: %+v, %v", submitted, err)
	}
	if err := b.journal.Close(); err != nil {
		t.Fatal(err)
	}
	b = newTestBridge(t, path, c, f)
	b.cycle(ctx, now.Add(20*time.Second))
	b.cycle(ctx, now.Add(21*time.Second))
	b.cycle(ctx, now.Add(22*time.Second))
	want := []string{"GoGoGo:om_request", "quote:om_alert", "reply", "reply", "remove:reaction-GoGoGo:om_request", "DONE:om_request"}
	if !slices.Equal(f.operations, want) {
		t.Fatalf("operations %v, want %v", f.operations, want)
	}
	if len(f.replies) != 2 || f.replies[0].uuid != f.replies[1].uuid || f.replies[1].target.ThreadID != "omt_thread" ||
		f.replies[1].target.MessageID != "om_request" || f.replies[1].text != "已定位告警" {
		t.Fatalf("incorrect Feishu replies: %+v", f.replies)
	}
}

func TestReactionFailureDoesNotBlockLongReply(t *testing.T) {
	ctx := t.Context()
	text := strings.Repeat("答复", replyChunkBytes/3)
	c := &fakeConnie{events: []logEntry{replyEvent(1, "connie-message", "reply-one", text)}}
	f := &fakeFeishu{failReactions: true}
	b := newTestBridge(t, journalPath(t), c, f)
	if err := b.receive(ctx, decodeEvent(t, exampleEvent)); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	b.cycle(ctx, now)
	b.cycle(ctx, now.Add(time.Second))
	if len(f.replies) != 2 || f.replies[0].uuid == f.replies[1].uuid || !utf8.ValidString(f.replies[0].text) ||
		f.replies[0].text+f.replies[1].text != text {
		t.Fatalf("long reply did not survive reaction failure: %d chunks", len(f.replies))
	}
}

func TestTerminalOutcomesClearReceiptWithoutMarkingDone(t *testing.T) {
	failure := logEntry{Cursor: 1, Kind: "delivery_receipt"}
	failure.Data.MessageID, failure.Data.DeliveryState = "connie-message", "failed"
	closed := logEntry{Cursor: 1, Kind: "router_reply_closed"}
	closed.Data.ItemID, closed.Data.Outcome = "connie-message", "cancelled"
	for _, event := range []logEntry{failure, closed} {
		t.Run(event.Kind, func(t *testing.T) {
			ctx := t.Context()
			c := &fakeConnie{events: []logEntry{event}}
			f := &fakeFeishu{}
			b := newTestBridge(t, journalPath(t), c, f)
			if err := b.receive(ctx, decodeEvent(t, exampleEvent)); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			b.cycle(ctx, now)
			b.cycle(ctx, now.Add(time.Second))
			want := []string{"GoGoGo:om_request", "quote:om_alert", "remove:reaction-GoGoGo:om_request"}
			if !slices.Equal(f.operations, want) {
				t.Fatalf("operations %v, want %v", f.operations, want)
			}
		})
	}
}

func TestUnconfirmedReplyStopsAfterDeduplicationWindow(t *testing.T) {
	ctx := t.Context()
	c := &fakeConnie{events: []logEntry{replyEvent(1, "connie-message", "reply-one", "答复")}}
	f := &fakeFeishu{firstReplyErr: providerError{status: http.StatusBadRequest, code: 230020}}
	b := newTestBridge(t, journalPath(t), c, f)
	if err := b.receive(ctx, decodeEvent(t, exampleEvent)); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	b.cycle(ctx, now)
	incoming, _ := fromEvent(b.config, decodeEvent(t, exampleEvent))
	id := digest(b.config.TenantKey, b.config.AppID, incoming.Origin.MessageID)
	entry, err := b.journal.FindMessage(ctx, id)
	if err != nil || entry.StopReason != "" || entry.RetryAt <= 0 {
		t.Fatalf("Feishu rate limit did not schedule a retry: %d, %v", entry.RetryAt, err)
	}
	b.cycle(ctx, now.Add(replyRetryWindow+time.Second))
	b.cycle(ctx, now.Add(replyRetryWindow+2*time.Second))
	entry, err = b.journal.FindMessage(ctx, id)
	if err != nil || entry.StopReason != "reply_unconfirmed" || entry.SentID != "" || entry.ReceivedReaction != "" || len(f.replies) != 1 || slices.Contains(f.operations, "DONE:om_request") {
		t.Fatalf("expired reply did not preserve its uncertain state: %s, %v, operations %v", entry.StopReason, err, f.operations)
	}
}

func TestBridgeLogsStructuredEventsWithoutRawIDsOrErrors(t *testing.T) {
	ctx := t.Context()
	const privateError = "https://example.invalid/socket?session=fixture-session-value /private/fixture-path"
	c := &fakeConnie{loseSubmit: true, events: []logEntry{replyEvent(1, "connie-message", "reply-one", "private reply body")}}
	f := &fakeFeishu{firstReplyErr: errors.New(privateError), failReactions: true}
	b := newTestBridge(t, journalPath(t), c, f)
	var out bytes.Buffer
	b.logger = slogx.NewJSONLogger(&out)
	if err := b.receive(ctx, decodeEvent(t, exampleEvent)); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	b.cycle(ctx, now)
	b.cycle(ctx, now.Add(10*time.Second))
	b.cycle(ctx, now.Add(20*time.Second))
	for _, raw := range []string{"om_request", "connie-message", "reply-one", "om_posted", "fixture-session-value", "/private/fixture-path",
		"private reply body", "lost Connie response", "reaction unavailable", `"error"`} {
		if strings.Contains(out.String(), raw) {
			t.Errorf("diagnostics exposed %q", raw)
		}
	}
	entries := make(map[string]map[string]any)
	for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte{'\n'}) {
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil || entry["component"] != "server" || entry["provider"] != "feishu" || entry["msg"] != entry["event"] {
			t.Fatalf("invalid structured event: %s (%v)", line, err)
		}
		event, _ := entry["event"].(string)
		entries[event] = entry
	}
	for event, field := range map[string]string{
		"im.message_accepted": "message_id_hash", "im.message_submitted": "connie_message_id_hash",
		"im.reply_failed": "reply_id_hash", "im.reply_posted": "reply_message_id_hash", "im.reaction_failed": "message_id_hash",
	} {
		if hash, _ := entries[event][field].(string); !strings.HasPrefix(hash, "sha256:") || len(hash) != 71 {
			t.Errorf("%s did not include %s: %v", event, field, entries[event])
		}
	}
	if entries["im.reply_failed"]["reason"] != "outcome_unknown" || entries["im.work_retry"]["stage"] != "submit" {
		t.Fatalf("missing fixed diagnostics: %v", entries)
	}
}
