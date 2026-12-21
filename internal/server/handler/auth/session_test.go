package auth_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connie/internal/server/handler"
	"connie/internal/server/handler/auth"
	"connie/internal/server/model"
)

func TestWorkbenchLoginCookie(t *testing.T) {
	const host = "localhost:8788"
	secret := strings.Repeat("a", 32) + strings.Repeat("b", 32)
	s := &handler.API{Login: func(ctx context.Context, session string, req auth.Request) (model.Object, int) {
		action := req.Action
		if action == "finish" {
			return model.Object{"session": secret}, 200
		}
		return model.Object{"authenticated": session == secret && action != "logout"}, 200
	}}
	router := s.NewRouter(&handler.ListenerConfig{InstanceKey: strings.Repeat("c", 64)})
	call := func(action, header string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://"+host+"/workbench/session", strings.NewReader(`{"action":"`+action+`"}`))
		req = req.WithContext(handler.ListenerContext(req.Context(), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}))
		req.Header.Set("Origin", "http://"+host)
		req.Header.Set("Content-Type", "application/json")
		if header != "" {
			req.Header.Set(auth.LoginHeader, header)
		}
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("%s: %d", action, w.Code)
		}
		return w
	}
	result := call("finish", "")
	var body struct{ Session string }
	if json.Unmarshal(result.Body.Bytes(), &body) != nil || body.Session != secret[:32] || strings.Contains(result.Body.String(), secret[32:]) {
		t.Fatal("invalid session split")
	}
	cookie := result.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge != 2592000 || cookie.Path != "/" || cookie.Value != secret[32:] {
		t.Fatal("invalid cookie")
	}
	for _, w := range []*httptest.ResponseRecorder{
		call("renew", "", cookie), call("renew", body.Session), call("renew", body.Session, cookie, cookie),
		call("renew", body.Session, &http.Cookie{Name: "connie_session_8787", Value: cookie.Value}),
	} {
		if w.Header().Get("Set-Cookie") != "" || !strings.Contains(w.Body.String(), `"authenticated":false`) {
			t.Fatal("invalid renewal")
		}
	}
	if call("status", body.Session, cookie).Header().Get("Set-Cookie") != "" {
		t.Fatal("polling renewed cookie")
	}
	if call("renew", body.Session, cookie).Result().Cookies()[0].MaxAge != 2592000 {
		t.Fatal("renewal failed")
	}
	if call("logout", body.Session, cookie).Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("logout failed")
	}
}
