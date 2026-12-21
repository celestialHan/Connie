package model

import (
	"regexp"
	"unicode/utf8"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
)

var imMillis = regexp.MustCompile(`^[0-9]{1,16}$`)

func IMChannelID(v any) bool {
	s, ok := v.(string)
	return ok && ValidIMProvider(s)
}

func IMText(limit int) jsonx.Rule {
	return func(v any) bool {
		s, ok := v.(string)
		return ok && s != "" && utf8.RuneCountInString(s) <= limit
	}
}

func ValidIMMessageOrigin(v any) bool {
	name := IMText(160)
	if !jsonx.Shape(v, map[string]jsonx.Rule{
		"channel": IMChannelID, "chat_id": protocol.ValidID, "chat_type": jsonx.Enum("group", "direct"), "message_id": protocol.ValidID,
	}, map[string]jsonx.Rule{
		"sender_id": protocol.ValidID, "sender_open_id": protocol.ValidID,
		"chat_name": name, "sender_display_name": name, "topic_title": name,
		"thread_id": protocol.ValidID, "root_id": protocol.ValidID, "parent_id": protocol.ValidID,
		"create_time": func(v any) bool { s, ok := v.(string); return ok && imMillis.MatchString(s) },
		"mentions": func(v any) bool {
			mentions, ok := v.([]any)
			return ok && len(mentions) <= 50 && jsonx.Array(func(v any) bool {
				m, ok := v.(Object)
				return ok && jsonx.Has(m, "id") != jsonx.Has(m, "open_id") &&
					jsonx.Shape(m, map[string]jsonx.Rule{"key": protocol.ValidID}, map[string]jsonx.Rule{"id": protocol.ValidID, "open_id": protocol.ValidID, "display_name": name})
			})(v)
		},
		"quote": func(v any) bool {
			return jsonx.Shape(v, map[string]jsonx.Rule{"message_id": protocol.ValidID, "status": jsonx.Enum("available", "unavailable")},
				map[string]jsonx.Rule{"sender_display_name": name, "text_excerpt": IMText(500)})
		},
	}) {
		return false
	}
	origin := v.(Object)
	if jsonx.Has(origin, "sender_id") == jsonx.Has(origin, "sender_open_id") {
		return false
	}
	quote := jsonx.Obj(origin, "quote")
	return quote == nil || quote["message_id"] == origin["parent_id"] &&
		(jsonx.Has(quote, "text_excerpt") == (jsonx.Str(quote, "status") == "available"))
}
