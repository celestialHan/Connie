package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"connie/internal/local/host"
)

func TestRouterLogPagesStayWithinToolBudget(t *testing.T) {
	const path = "/v1/collab/spaces/space/log"
	for _, tc := range []struct {
		name        string
		sizes       []int
		wantOmitted []int
	}{
		{"event count limit", make([]int, 39), nil},
		{"tool response byte limit", []int{10000, 10000, 10000}, nil},
		{"oversized event between normal events", []int{0, 30000, 0}, []int{2}},
		{"oversized upstream response", []int{0, 900000, 900000, 900000, 900000, 900000, 0}, []int{2, 3, 4, 5, 6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &Daemon{HTTP: localTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				after, err := strconv.Atoi(r.URL.Query().Get("after"))
				limit, limitErr := strconv.Atoi(r.URL.Query().Get("limit"))
				if r.URL.Path != path || r.Header.Get("Authorization") != "Bearer router-token" ||
					err != nil || limitErr != nil || after < 0 || limit < 1 || limit > routerLogPageSize+1 {
					t.Errorf("invalid upstream request: %s", r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				items := make([]object, 0)
				for i := after; i < min(after+limit, len(tc.sizes)); i++ {
					items = append(items, object{"cursor": i + 1, "kind": "message", "seq": 1, "data": strings.Repeat("x", tc.sizes[i])})
				}
				_ = json.NewEncoder(w).Encode(object{"items": items})
			}))}

			var cursor int64
			var seen int
			var omitted []int
			for more := true; more; {
				page, err := d.routerLogPage(t.Context(), "router-token", path, strconv.FormatInt(cursor, 10))
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(page)
				if err != nil || len(encoded) > host.MaxToolResultBytes {
					t.Fatalf("page exceeds tool budget: %d bytes, err=%v", len(encoded), err)
				}
				for _, item := range page.Items {
					var event struct {
						Cursor      int
						DataOmitted bool `json:"data_omitted"`
					}
					seen++
					if err := json.Unmarshal(item, &event); err != nil || event.Cursor != seen {
						t.Fatalf("log cursor: got %d want %d, err=%v", event.Cursor, seen, err)
					}
					if event.DataOmitted {
						omitted = append(omitted, seen)
					}
				}
				if page.HasMore && page.NextAfter <= cursor {
					t.Fatal("continuation did not advance")
				}
				cursor, more = page.NextAfter, page.HasMore
			}
			if seen != len(tc.sizes) || !slices.Equal(omitted, tc.wantOmitted) {
				t.Fatalf("events=%d omitted=%v, want %d events and omitted=%v", seen, omitted, len(tc.sizes), tc.wantOmitted)
			}
			empty, err := d.routerLogPage(t.Context(), "router-token", path, strconv.FormatInt(cursor, 10))
			if err != nil || empty.HasMore || len(empty.Items) != 0 || empty.NextAfter != cursor {
				t.Fatalf("empty page: %+v %v", empty, err)
			}
		})
	}
}
