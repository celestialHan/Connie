package server

import (
	"regexp"
	"unicode/utf8"

	"connie/server/internal/im"
)

var imMillis = regexp.MustCompile(`^[0-9]{1,16}$`)

func imChannelID(v any) bool {
	s, ok := v.(string)
	return ok && im.ValidProvider(s)
}

func imText(limit int) rule {
	return func(v any) bool {
		s, ok := v.(string)
		return ok && s != "" && utf8.RuneCountInString(s) <= limit
	}
}

func validIMMessageOrigin(v any) bool {
	name := imText(160)
	if !shape(v, map[string]rule{
		"channel": imChannelID, "chat_id": id, "chat_type": enum("group", "direct"), "message_id": id,
	}, map[string]rule{
		"sender_id": id, "sender_open_id": id,
		"chat_name": name, "sender_display_name": name, "topic_title": name,
		"thread_id": id, "root_id": id, "parent_id": id,
		"create_time": func(v any) bool { s, ok := v.(string); return ok && imMillis.MatchString(s) },
		"mentions": func(v any) bool {
			mentions, ok := v.([]any)
			return ok && len(mentions) <= 50 && array(func(v any) bool {
				m, ok := v.(Object)
				return ok && has(m, "id") != has(m, "open_id") &&
					shape(m, map[string]rule{"key": id}, map[string]rule{"id": id, "open_id": id, "display_name": name})
			})(v)
		},
		"quote": func(v any) bool {
			return shape(v, map[string]rule{"message_id": id, "status": enum("available", "unavailable")},
				map[string]rule{"sender_display_name": name, "text_excerpt": imText(500)})
		},
	}) {
		return false
	}
	origin := v.(Object)
	if has(origin, "sender_id") == has(origin, "sender_open_id") {
		return false
	}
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
