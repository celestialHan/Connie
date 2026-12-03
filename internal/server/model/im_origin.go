package model

import (
	"regexp"
	"unicode/utf8"

	"connie/internal/pkg/wirejson"
)

var imMillis = regexp.MustCompile(`^[0-9]{1,16}$`)

func IMChannelID(v any) bool {
	s, ok := v.(string)
	return ok && ValidIMProvider(s)
}

func IMText(limit int) wirejson.Rule {
	return func(v any) bool {
		s, ok := v.(string)
		return ok && s != "" && utf8.RuneCountInString(s) <= limit
	}
}

func ValidIMMessageOrigin(v any) bool {
	name := IMText(160)
	if !wirejson.Shape(v, map[string]wirejson.Rule{
		"channel": IMChannelID, "chat_id": wirejson.ID, "chat_type": wirejson.Enum("group", "direct"), "message_id": wirejson.ID,
	}, map[string]wirejson.Rule{
		"sender_id": wirejson.ID, "sender_open_id": wirejson.ID,
		"chat_name": name, "sender_display_name": name, "topic_title": name,
		"thread_id": wirejson.ID, "root_id": wirejson.ID, "parent_id": wirejson.ID,
		"create_time": func(v any) bool { s, ok := v.(string); return ok && imMillis.MatchString(s) },
		"mentions": func(v any) bool {
			mentions, ok := v.([]any)
			return ok && len(mentions) <= 50 && wirejson.Array(func(v any) bool {
				m, ok := v.(Object)
				return ok && wirejson.Has(m, "id") != wirejson.Has(m, "open_id") &&
					wirejson.Shape(m, map[string]wirejson.Rule{"key": wirejson.ID}, map[string]wirejson.Rule{"id": wirejson.ID, "open_id": wirejson.ID, "display_name": name})
			})(v)
		},
		"quote": func(v any) bool {
			return wirejson.Shape(v, map[string]wirejson.Rule{"message_id": wirejson.ID, "status": wirejson.Enum("available", "unavailable")},
				map[string]wirejson.Rule{"sender_display_name": name, "text_excerpt": IMText(500)})
		},
	}) {
		return false
	}
	origin := v.(Object)
	if wirejson.Has(origin, "sender_id") == wirejson.Has(origin, "sender_open_id") {
		return false
	}
	quote := wirejson.Obj(origin, "quote")
	return quote == nil || quote["message_id"] == origin["parent_id"] &&
		(wirejson.Has(quote, "text_excerpt") == (wirejson.Str(quote, "status") == "available"))
}
