package member

import (
	"net/url"
	"strconv"

	"connie/internal/server/model"
)

func WorkQuery(query url.Values) (after int64, page string, limit int, err error) {
	for key, values := range query {
		if len(values) != 1 || (key != "after" && key != "cursor" && key != "limit") {
			return 0, "", 0, model.Invalid
		}
	}
	if query.Has("cursor") {
		page = query.Get("cursor")
		if query.Has("after") || page == "" || len(page) > 2048 {
			return 0, "", 0, model.Invalid
		}
	}
	if query.Has("limit") {
		limit, err = strconv.Atoi(query.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return 0, "", 0, model.Invalid
		}
	}
	if query.Has("after") {
		after, err = strconv.ParseInt(query.Get("after"), 10, 64)
		if err != nil || after < 0 {
			return 0, "", 0, model.Invalid
		}
	}
	return after, page, limit, nil
}
