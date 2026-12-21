package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"connie/internal/daemon/daemontest"
	"connie/internal/serverapi"
)

func TestExpiredRoleCredentialIsNotReused(t *testing.T) {
	fields := object{"role": "router", "space_id": "project", "claim_id": "claim"}
	key, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	api := daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != serverapi.Route("tokens") || r.Header.Get("Authorization") != "Bearer daemon-secret" {
			t.Errorf("unexpected credential request %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(Credential{Token: "fresh", Expires: time.Now().Add(time.Hour).UnixMilli()})
	}))
	client := Client{HTTP: api, Token: "daemon-secret",
		credentials: map[string]Credential{string(key): {Token: "expired", Expires: time.Now().Add(-time.Hour).UnixMilli()}}}
	token, err := client.Role(t.Context(), fields)
	if err != nil || token != "fresh" {
		t.Fatalf("expired grant renewal = %q, %v", token, err)
	}
}

func TestRenewalDoesNotBlockOtherRolesOrSurviveInvalidation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	client := Client{HTTP: daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := "fresh"
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
			token = "stale"
		}
		json.NewEncoder(w).Encode(Credential{Token: token, Expires: time.Now().Add(time.Hour).UnixMilli()})
	}))}
	fields := object{"role": "router", "claim_id": "one"}
	done := make(chan error, 1)
	go func() {
		_, err := client.Role(ctx, fields)
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("renewal did not start")
	}
	if token, err := client.Role(ctx, object{"role": "worker", "claim_id": "two"}); err != nil || token != "fresh" || ctx.Err() != nil {
		t.Fatal("independent role blocked", err)
	}
	client.InvalidateCredentials()
	if token, err := client.Role(ctx, fields); err != nil || token != "fresh" {
		t.Fatal("new generation did not renew", err)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("old grant escaped invalidation")
	}
	if token, err := client.Role(ctx, fields); err != nil || token != "fresh" || calls.Load() != 3 {
		t.Fatal("late renewal overwrote current grant", err)
	}
}

func TestRequestCredentialRefresh(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		stale     bool
		renewal   error
		rejection bool
	}{
		{"unauthorized", http.StatusUnauthorized, false, nil, false},
		{"forbidden", http.StatusForbidden, false, nil, false},
		{"stale epoch", http.StatusForbidden, true, nil, false},
		{"still forbidden", http.StatusForbidden, true, nil, true},
		{"refresh denied", http.StatusForbidden, true, errors.New("membership mismatch"), false},
		{"server error", http.StatusServiceUnavailable, false, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refreshes []bool
			var tokens []string
			rejected := &serverapi.HTTPError{Status: tc.status, CredentialStale: tc.stale}
			out, err := WithCredential(func(refresh bool) (string, error) {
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
			case tc.status != http.StatusUnauthorized && !tc.stale:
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
