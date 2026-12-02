package feishuim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"connie/server/pkg/log"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkcontact "github.com/larksuite/oapi-sdk-go/v3/service/contact/v3"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

type feishuClient struct {
	sdk   *lark.Client
	chat  cachedName
	users map[string]cachedName
}

type cachedName struct {
	name    string
	expires time.Time
}

type providerError struct {
	status, code int
}

func (e providerError) Error() string {
	return fmt.Sprintf("Feishu request failed (HTTP %d, code %d)", e.status, e.code)
}

func (e providerError) definiteRejection() bool {
	return !e.rateLimited() && (e.status == http.StatusBadRequest || e.status == http.StatusNotFound || e.status == http.StatusForbidden)
}

func (e providerError) rateLimited() bool {
	// Feishu uses HTTP 400 for some rate limits.
	return e.status == http.StatusTooManyRequests || e.code == 230020 || e.code == 99991400
}

func providerFailure(response *larkcore.ApiResp, code int) error {
	var status int
	if response != nil {
		status = response.StatusCode
	}
	return providerError{status: status, code: code}
}

func newFeishuClient(cfg Config, secret string, logger *slog.Logger,
	receive func(context.Context, *larkim.P2MessageReceiveV1) error) (*feishuClient, *larkws.Client) {
	// Use our own diagnostics. SDK trace messages may include raw event payloads.
	logLevel := larkcore.LogLevelError + 1
	httpClient := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	sdk := lark.NewClient(cfg.AppID, secret, lark.WithLogLevel(logLevel), lark.WithHttpClient(httpClient))
	events := dispatcher.NewEventDispatcher("", "").OnP2MessageReceiveV1(receive)
	events.InitConfig(larkevent.WithLogLevel(logLevel))
	ws := larkws.NewClient(cfg.AppID, secret, larkws.WithLogLevel(logLevel), larkws.WithHttpClient(httpClient),
		larkws.WithEventHandler(events),
		larkws.WithOnReady(func() { log.Emit(logger, slog.LevelInfo, "feishu", "feishu.websocket_connected") }),
		larkws.WithOnReconnecting(func() { log.Emit(logger, slog.LevelWarn, "feishu", "feishu.websocket_reconnecting") }),
		larkws.WithOnReconnected(func() { log.Emit(logger, slog.LevelInfo, "feishu", "feishu.websocket_reconnected") }))
	return &feishuClient{sdk: sdk, users: make(map[string]cachedName)}, ws
}

func (f *feishuClient) chatName(ctx context.Context, chatID string) string {
	if time.Now().Before(f.chat.expires) {
		return f.chat.name
	}
	var name string
	res, err := f.sdk.Im.V1.Chat.Get(ctx, larkim.NewGetChatReqBuilder().ChatId(chatID).Build())
	if err == nil && res.Success() && res.Data != nil {
		name = shorten(value(res.Data.Name), 160)
	}
	f.chat = cacheName(name)
	return name
}

func (f *feishuClient) userName(ctx context.Context, openID string) string {
	if !validID(openID, "ou_") {
		return ""
	}
	if cached := f.users[openID]; time.Now().Before(cached.expires) {
		return cached.name
	}
	var name string
	res, err := f.sdk.Contact.V3.User.Get(ctx, larkcontact.NewGetUserReqBuilder().UserId(openID).UserIdType("open_id").Build())
	if err == nil && res.Success() && res.Data != nil && res.Data.User != nil {
		name = shorten(value(res.Data.User.Name), 160)
	}
	if len(f.users) >= 256 {
		clear(f.users)
	}
	f.users[openID] = cacheName(name)
	return name
}

func cacheName(name string) cachedName {
	duration := 5 * time.Minute
	if name == "" {
		duration = 30 * time.Second
	}
	return cachedName{name, time.Now().Add(duration)}
}

func (f *feishuClient) quoted(ctx context.Context, chatID, messageID string) quote {
	result := quote{MessageID: messageID, Status: "unavailable"}
	res, err := f.sdk.Im.V1.Message.Get(ctx, larkim.NewGetMessageReqBuilder().MessageId(messageID).Build())
	if err != nil || !res.Success() || res.Data == nil {
		return result
	}
	for _, item := range res.Data.Items {
		if item == nil || value(item.MessageId) != messageID || value(item.ChatId) != chatID ||
			value(item.Deleted) || value(item.MsgType) != "text" || item.Body == nil {
			continue
		}
		text := shorten(feishuText(value(item.Body.Content)), 500)
		if text == "" {
			return result
		}
		result.Status, result.TextExcerpt = "available", text
		if item.Sender != nil {
			result.SenderDisplayName = shorten(value(item.Sender.SenderName), 160)
			if result.SenderDisplayName == "" && value(item.Sender.SenderType) == "user" {
				result.SenderDisplayName = f.userName(ctx, value(item.Sender.Id))
			}
		}
		return result
	}
	return result
}

func (f *feishuClient) reply(ctx context.Context, target origin, text, uuid string) (string, error) {
	content, _ := json.Marshal(struct {
		Text string `json:"text"`
	}{text})
	res, err := f.sdk.Im.V1.Message.Reply(ctx, larkim.NewReplyMessageReqBuilder().MessageId(target.MessageID).
		Body(larkim.NewReplyMessageReqBodyBuilder().Content(string(content)).MsgType("text").Uuid(uuid).
			ReplyInThread(target.ThreadID != "").Build()).Build())
	if err != nil {
		return "", errors.New("Feishu reply outcome could not be confirmed")
	}
	if !res.Success() {
		return "", providerFailure(res.ApiResp, res.Code)
	}
	if res.Data == nil || !validID(value(res.Data.MessageId), "om_") {
		return "", errors.New("Feishu reply did not return a message ID")
	}
	return value(res.Data.MessageId), nil
}

func (f *feishuClient) addReaction(ctx context.Context, messageID, emoji string) (string, error) {
	res, err := f.sdk.Im.V1.MessageReaction.Create(ctx, larkim.NewCreateMessageReactionReqBuilder().MessageId(messageID).
		Body(larkim.NewCreateMessageReactionReqBodyBuilder().ReactionType(larkim.NewEmojiBuilder().EmojiType(emoji).Build()).Build()).Build())
	if err != nil {
		return "", errors.New("Feishu reaction outcome could not be confirmed")
	}
	if !res.Success() {
		return "", providerFailure(res.ApiResp, res.Code)
	}
	if res.Data == nil || value(res.Data.ReactionId) == "" {
		return "", errors.New("Feishu did not return a reaction ID")
	}
	return value(res.Data.ReactionId), nil
}

func (f *feishuClient) removeReaction(ctx context.Context, messageID, reactionID string) error {
	res, err := f.sdk.Im.V1.MessageReaction.Delete(ctx, larkim.NewDeleteMessageReactionReqBuilder().
		MessageId(messageID).ReactionId(reactionID).Build())
	if err != nil {
		return errors.New("Feishu reaction removal could not be confirmed")
	}
	if !res.Success() && (res.ApiResp == nil || res.StatusCode != http.StatusNotFound) {
		return providerFailure(res.ApiResp, res.Code)
	}
	return nil
}
