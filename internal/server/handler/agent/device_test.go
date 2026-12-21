package agent_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connie/internal/protocol/devicerpc"
	"connie/internal/server/handler"
	"connie/internal/server/handler/auth"
	"connie/internal/server/model"
)

func TestDeviceActionsRequireWorkbenchLogin(t *testing.T) {
	const origin = "http://localhost:8788"
	secret := strings.Repeat("a", 64)
	var calls []devicerpc.Request
	api := &handler.API{
		Login: func(ctx context.Context, session string, req auth.Request) (model.Object, int) {
			if req.Action != "status" {
				t.Fatalf("unexpected login action %s", req.Action)
			}
			return model.Object{"authenticated": session == secret}, 200
		},
		Device: func(ctx context.Context, req devicerpc.Request) (model.Object, int) {
			calls = append(calls, req)
			if req.Method == "codex_status" {
				return model.Object{"code": "unavailable"}, 503
			}
			return model.Object{"revision": "next"}, 200
		},
	}
	embedded := api.NewRouter(nil)
	router := api.NewRouter(&handler.ListenerConfig{})
	w := httptest.NewRecorder()
	embedded.ServeHTTP(w, httptest.NewRequest(http.MethodPost, origin+"/workbench/session", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("paired device exposed session endpoint in-process: %d", w.Code)
	}
	post := func(body string, signed bool, want int) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, origin+"/workbench/session", strings.NewReader(body))
		r = r.WithContext(handler.ListenerContext(r.Context(), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		if signed {
			r.Header.Set(auth.LoginHeader, secret[:32])
			r.AddCookie(&http.Cookie{Name: "connie_session_8788", Value: secret[32:]})
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("status %d, want %d", w.Code, want)
		}
		return w.Body.String()
	}
	const save = `{"action":"codex_save","space_id":"project","settings":{"key":"value"},"revision":"first"}`
	post(save, false, 401)
	post(`{"action":"approval"}`, true, 400)
	post(`{"action":"status"}`, false, 200)
	if len(calls) != 0 {
		t.Fatal("unauthorized device access")
	}
	if status := post(`{"action":"status"}`, true, 200); !strings.Contains(status, `"authenticated":true`) {
		t.Fatal("offline Daemon invalidated workbench login")
	}
	post(save, true, 200)
	if len(calls) != 2 || calls[0].Method != "codex_status" || calls[1].Method != "codex_save" || calls[1].Space != "project" || calls[1].Revision != "first" || string(calls[1].Settings) != `{"key":"value"}` || calls[1].Session != "" {
		t.Fatal("unexpected device request")
	}
}
