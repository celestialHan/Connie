package feishuim

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

// Config binds one Feishu group to one existing Connie space.
type Config struct {
	AppID            string            `json:"app_id"`
	TenantKey        string            `json:"tenant_key"`
	BotOpenID        string            `json:"bot_open_id"`
	ChatID           string            `json:"chat_id"`
	ChatName         string            `json:"chat_name,omitempty"`
	SpaceID          string            `json:"space_id"`
	AllowedSenders   map[string]string `json:"allowed_senders"`
	DisableReactions bool              `json:"disable_reactions,omitempty"`
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,124}$`)
var mentionKey = regexp.MustCompile(`^@_user_[0-9]{1,4}$`)
var milliseconds = regexp.MustCompile(`^[0-9]{1,16}$`)

func validID(s, prefix string) bool {
	return strings.HasPrefix(s, prefix) && identifier.MatchString(strings.TrimPrefix(s, prefix))
}

func (c Config) validate() error {
	if !validID(c.AppID, "cli_") || !identifier.MatchString(c.TenantKey) || !validID(c.BotOpenID, "ou_") ||
		!validID(c.ChatID, "oc_") || !identifier.MatchString(c.SpaceID) || len(c.AllowedSenders) == 0 {
		return errors.New("invalid Feishu app, tenant, group, space, or sender configuration")
	}
	for id := range c.AllowedSenders {
		if !validID(id, "ou_") || id == c.BotOpenID {
			return errors.New("invalid Feishu sender configuration")
		}
	}
	return nil
}

func (c Config) bindingKey() string {
	return digest(c.TenantKey, c.AppID, c.BotOpenID, c.ChatID, c.SpaceID)
}

type message struct {
	Text   string `json:"text"`
	Origin origin `json:"origin"`
}

type origin struct {
	Channel           string    `json:"channel"`
	ChatID            string    `json:"chat_id"`
	ChatType          string    `json:"chat_type"`
	ChatName          string    `json:"chat_name,omitempty"`
	MessageID         string    `json:"message_id"`
	ThreadID          string    `json:"thread_id,omitempty"`
	RootID            string    `json:"root_id,omitempty"`
	ParentID          string    `json:"parent_id,omitempty"`
	CreateTime        string    `json:"create_time,omitempty"`
	SenderID          string    `json:"sender_id,omitempty"`
	LegacySenderID    string    `json:"sender_open_id,omitempty"`
	SenderDisplayName string    `json:"sender_display_name,omitempty"`
	Mentions          []mention `json:"mentions,omitempty"`
	Quote             *quote    `json:"quote,omitempty"`
}

func (o origin) senderID() string {
	if o.SenderID != "" {
		return o.SenderID
	}
	return o.LegacySenderID
}

type mention struct {
	Key         string `json:"key"`
	ID          string `json:"id,omitempty"`
	LegacyID    string `json:"open_id,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
}

type quote struct {
	MessageID         string `json:"message_id"`
	Status            string `json:"status"`
	SenderDisplayName string `json:"sender_display_name,omitempty"`
	TextExcerpt       string `json:"text_excerpt,omitempty"`
}

func fromEvent(cfg Config, event *larkim.P2MessageReceiveV1) (message, bool) {
	if event == nil || event.EventV2Base == nil || event.EventV2Base.Header == nil ||
		event.Event == nil || event.Event.Sender == nil || event.Event.Message == nil {
		return message{}, false
	}
	header := event.EventV2Base.Header
	if header.AppID != cfg.AppID || header.TenantKey != cfg.TenantKey {
		return message{}, false
	}
	sender, raw := event.Event.Sender, event.Event.Message
	if value(sender.SenderType) != "user" || sender.SenderId == nil ||
		(value(sender.TenantKey) != "" && value(sender.TenantKey) != cfg.TenantKey) || value(raw.ChatId) != cfg.ChatID ||
		value(raw.ChatType) != "group" || value(raw.MessageType) != "text" || !validID(value(raw.MessageId), "om_") {
		return message{}, false
	}
	user := value(sender.SenderId.OpenId)
	if _, allowed := cfg.AllowedSenders[user]; !allowed || user == cfg.BotOpenID {
		return message{}, false
	}
	o := origin{Channel: providerID, ChatID: cfg.ChatID, ChatType: "group", MessageID: value(raw.MessageId),
		ThreadID: optionalID(raw.ThreadId, "omt_"), RootID: optionalID(raw.RootId, "om_"), ParentID: optionalID(raw.ParentId, "om_"),
		SenderID: user}
	if milliseconds.MatchString(value(raw.CreateTime)) {
		o.CreateTime = value(raw.CreateTime)
	}
	text := feishuText(value(raw.Content))
	if strings.TrimSpace(text) == "" || len(text) > 150*1024 {
		return message{}, false
	}
	mentionedBot := false
	for _, candidate := range raw.Mentions {
		if candidate == nil || candidate.Id == nil {
			continue
		}
		key, openID := value(candidate.Key), value(candidate.Id.OpenId)
		if !mentionKey.MatchString(key) || !validID(openID, "ou_") {
			continue
		}
		mentionedBot = mentionedBot || openID == cfg.BotOpenID
		if len(o.Mentions) < 50 {
			o.Mentions = append(o.Mentions, mention{Key: key, ID: openID, DisplayName: shorten(value(candidate.Name), 160)})
		}
	}
	return message{Text: text, Origin: o}, mentionedBot
}

func feishuText(content string) string {
	var payload struct {
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(content), &payload) != nil {
		return ""
	}
	return payload.Text
}

func optionalID(p *string, prefix string) string {
	s := value(p)
	if validID(s, prefix) {
		return s
	}
	return ""
}

func value[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

func shorten(s string, count int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > count {
		return string([]rune(s)[:count])
	}
	return s
}

func digest(parts ...string) string {
	key, _ := json.Marshal(parts)
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
}
