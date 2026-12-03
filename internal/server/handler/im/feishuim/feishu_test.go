package feishuim

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	lark "github.com/larksuite/oapi-sdk-go/v3"
)

type sdkTransport func(req *http.Request) (*http.Response, error)

func (f sdkTransport) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestFeishuSDKReplyReactionAndQuoteScope(t *testing.T) {
	const uuid = "8daa1cfc7201d778b41f2e477d290d42"
	transport := sdkTransport(func(r *http.Request) (*http.Response, error) {
		var body string
		switch r.Method + " " + r.URL.Path {
		case "POST /open-apis/auth/v3/tenant_access_token/internal":
			body = `{"code":0,"tenant_access_token":"fixture-token","expire":7200}`
		case "POST /open-apis/im/v1/messages/om_request/reply":
			var request struct {
				Content       string `json:"content"`
				Type          string `json:"msg_type"`
				UUID          string `json:"uuid"`
				ReplyInThread bool   `json:"reply_in_thread"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Type != "text" ||
				request.UUID != uuid || !request.ReplyInThread || feishuText(request.Content) != "已定位告警" ||
				r.Header.Get("Authorization") != "Bearer fixture-token" {
				t.Fatalf("unexpected reply request: %+v, %v", request, err)
			}
			body = `{"code":0,"data":{"message_id":"om_posted"}}`
		case "POST /open-apis/im/v1/messages/om_request/reactions":
			var request struct {
				Reaction struct {
					Emoji string `json:"emoji_type"`
				} `json:"reaction_type"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Reaction.Emoji != "GoGoGo" {
				t.Fatalf("unexpected reaction request: %+v, %v", request, err)
			}
			body = `{"code":0,"data":{"reaction_id":"reaction-one"}}`
		case "DELETE /open-apis/im/v1/messages/om_request/reactions/reaction-one":
			body = `{"code":0}`
		case "GET /open-apis/im/v1/messages/om_alert":
			body = `{"code":0,"data":{"items":[{"message_id":"om_alert","chat_id":"oc_other","msg_type":"text","body":{"content":"{\"text\":\"private\"}"}}]}}`
		default:
			t.Fatalf("unexpected Feishu route %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)),
			Header: http.Header{"Content-Type": {"application/json"}}}, nil
	})
	f := feishuClient{sdk: lark.NewClient("cli_wire_fixture", "fixture-secret", lark.WithHttpClient(transport))}
	ctx := t.Context()
	posted, err := f.reply(ctx, origin{MessageID: "om_request", ThreadID: "omt_thread"}, "已定位告警", uuid)
	if err != nil || posted != "om_posted" {
		t.Fatalf("reply: %q, %v", posted, err)
	}
	reaction, err := f.addReaction(ctx, "om_request", "GoGoGo")
	if err != nil || reaction != "reaction-one" {
		t.Fatalf("reaction: %q, %v", reaction, err)
	}
	if err := f.removeReaction(ctx, "om_request", reaction); err != nil {
		t.Fatal(err)
	}
	if quote := f.quoted(ctx, "oc_bound", "om_alert"); quote.Status != "unavailable" || quote.TextExcerpt != "" {
		t.Fatalf("cross-group quote: %+v", quote)
	}
}
