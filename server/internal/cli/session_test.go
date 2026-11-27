package cli

import (
	"errors"
	"net/http"
	"reflect"
	"testing"

	"connie/server/internal/daemon"
)

func TestCooperativeRequestRefresh(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		renewal   error
		rejection bool
	}{
		{"unauthorized", http.StatusUnauthorized, nil, false},
		{"forbidden", http.StatusForbidden, nil, false},
		{"still forbidden", http.StatusForbidden, nil, true},
		{"refresh denied", http.StatusForbidden, errors.New("membership mismatch"), false},
		{"server error", http.StatusServiceUnavailable, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refreshes []bool
			var tokens []string
			rejected := &daemon.HTTPError{Status: tc.status}
			out, err := cooperativeRequest(func(refresh bool) (string, error) {
				refreshes = append(refreshes, refresh)
				if refresh {
					return "current", tc.renewal
				}
				return "old", nil
			}, func(token string) (map[string]any, error) {
				tokens = append(tokens, token)
				if token == "old" || tc.rejection {
					return nil, rejected
				}
				return map[string]any{"state": "detached"}, nil
			})
			wantTokens, wantRefreshes := []string{"old"}, []bool{false, true}
			wantErr := tc.renewal
			switch {
			case tc.status == http.StatusServiceUnavailable:
				wantRefreshes, wantErr = []bool{false}, rejected
			case tc.renewal == nil:
				wantTokens = append(wantTokens, "current")
				if tc.rejection {
					wantErr = rejected
				}
			}
			if err != wantErr || err == nil && out["state"] != "detached" ||
				!reflect.DeepEqual(refreshes, wantRefreshes) || !reflect.DeepEqual(tokens, wantTokens) {
				t.Fatalf("result = %v, error = %v, refresh calls = %v, sent with %v", out, err, refreshes, tokens)
			}
		})
	}
}
