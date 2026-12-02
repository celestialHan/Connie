package server

import (
	"regexp"
	"unicode/utf8"
)

var feishuIDPart = regexp.MustCompile(`^[A-Za-z0-9_-]{1,124}$`)
var feishuMillis = regexp.MustCompile(`^[0-9]{1,16}$`)
var feishuMentionKey = regexp.MustCompile(`^@_user_[0-9]{1,4}$`)

func feishuOriginID(prefix string) rule {
	return func(v any) bool {
		s, ok := v.(string)
		return ok && len(s) > len(prefix) && s[:len(prefix)] == prefix && feishuIDPart.MatchString(s[len(prefix):])
	}
}

func feishuOriginText(limit int) rule {
	return func(v any) bool {
		s, ok := v.(string)
		return ok && s != "" && utf8.RuneCountInString(s) <= limit
	}
}

func validFeishuMessageOrigin(v any) bool {
	messageID := feishuOriginID("om_")
	name := feishuOriginText(160)
	if !shape(v, map[string]rule{
		"channel": enum("feishu"), "chat_id": feishuOriginID("oc_"), "chat_type": enum("group"),
		"message_id": messageID, "sender_open_id": feishuOriginID("ou_"),
	}, map[string]rule{
		"chat_name": name, "sender_display_name": name, "topic_title": name,
		"thread_id": feishuOriginID("omt_"), "root_id": messageID, "parent_id": messageID,
		"create_time": func(v any) bool { s, ok := v.(string); return ok && feishuMillis.MatchString(s) },
		"mentions": func(v any) bool {
			mentions, ok := v.([]any)
			return ok && len(mentions) <= 50 && array(func(v any) bool {
				return shape(v, map[string]rule{
					"key":     func(v any) bool { s, ok := v.(string); return ok && feishuMentionKey.MatchString(s) },
					"open_id": feishuOriginID("ou_"),
				}, map[string]rule{"display_name": name})
			})(v)
		},
		"quote": func(v any) bool {
			return shape(v, map[string]rule{"message_id": messageID, "status": enum("available", "unavailable")},
				map[string]rule{"sender_display_name": name, "text_excerpt": feishuOriginText(500)})
		},
	}) {
		return false
	}
	origin := v.(Object)
	quote := obj(origin, "quote")
	return quote == nil || quote["message_id"] == origin["parent_id"] &&
		(has(quote, "text_excerpt") == (str(quote, "status") == "available"))
}

func (c *collabCall) logPageLimit() int {
	if c.logLimit == 0 {
		return -1
	}
	return c.logLimit
}
