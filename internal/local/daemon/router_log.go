package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
)

const routerLogPageSize = 12

type routerEventPage struct {
	Items     []json.RawMessage `json:"items"`
	NextAfter int64             `json:"next_after"`
	HasMore   bool              `json:"has_more"`
}

func (d *Daemon) routerLogPage(ctx context.Context, token, path, cursor string) (routerEventPage, error) {
	var after int64
	if cursor != "" {
		var err error
		after, err = strconv.ParseInt(cursor, 10, 64)
		if err != nil || after < 0 {
			return routerEventPage{}, host.ErrBinding
		}
	}

	var response struct {
		Items []json.RawMessage
	}
	limit := routerLogPageSize + 1
	for {
		query := fmt.Sprintf("?after=%d&limit=%d", after, limit)
		err := d.asRole(ctx, token, http.MethodGet, path+query, "", nil, &response)
		if err == nil {
			break
		}
		if limit == 1 || !errors.Is(err, collabclient.ErrResponseTooLarge) {
			return routerEventPage{}, err
		}
		limit /= 2
	}
	page := routerEventPage{Items: make([]json.RawMessage, 0, len(response.Items)), NextAfter: after}
	// Allow room for the page envelope and commas in the native tool result.
	remaining := host.MaxToolResultBytes - 256
	for i, item := range response.Items {
		if i == max(1, limit-1) {
			page.HasMore = true
			break
		}
		var entry struct {
			Cursor int64  `json:"cursor"`
			Kind   string `json:"kind"`
			Seq    int64  `json:"seq"`
		}
		if err := json.Unmarshal(item, &entry); err != nil || entry.Cursor <= page.NextAfter {
			return routerEventPage{}, host.ErrBinding
		}
		encoded, err := json.Marshal(item)
		if err != nil {
			return routerEventPage{}, err
		}
		if len(encoded)+1 > remaining {
			if i != 0 {
				page.HasMore = true
				break
			}
			// Expose the cursor of an oversized event and let the CLI read its body.
			encoded, err = json.Marshal(object{"cursor": entry.Cursor, "kind": entry.Kind, "seq": entry.Seq, "data_omitted": true})
			if err != nil {
				return routerEventPage{}, err
			}
			if len(encoded)+1 > remaining {
				return routerEventPage{}, host.ErrBinding
			}
		}
		page.Items = append(page.Items, encoded)
		page.NextAfter = entry.Cursor
		remaining -= len(encoded) + 1
	}
	// A one-event fallback has no room for a lookahead event.
	if limit == 1 && len(response.Items) == 1 {
		page.HasMore = true
	}
	return page, nil
}
