package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connie/internal/server/handler"
	"connie/web"
)

func openHTTPTestServer(t *testing.T) (*handler.Server, string) {
	t.Helper()
	cfg, err := handler.ParseConfig([]byte(`{"mock":false,"fixture_bearer":"fixture","executors":[{"executor_id":"pc-1","bearer":"executor","agent_ids":["a"]}],"mock_sources":[],"artifact_media_types":["text/plain"]}`))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	attachments := filepath.Join(root, "attachments")
	app, err := handler.Open(cfg, filepath.Join(root, "server.db"), filepath.Join(root, "artifacts"), attachments, handler.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	return app, attachments
}

func TestManagedHealthProof(t *testing.T) {
	key := strings.Repeat("a", 64)
	challenge := strings.Repeat("b", 64)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(challenge))
	want := hex.EncodeToString(mac.Sum(nil))
	app, attachments := openHTTPTestServer(t)
	for _, tc := range []struct {
		name, path, method, key, challenge, proof string
		status                                    int
	}{
		{"owned", "/healthz", "GET", key, challenge, want, 200},
		{"unmanaged", "/healthz", "GET", "", challenge, "", 200},
		{"malformed", "/healthz", "GET", key, "123", "", 200},
		{"malformed_path", "/healthz?probe", "GET", key, challenge, "", 200},
		{"observer", "/observe/", "GET", key, challenge, "", 200},
		{"wrong_method", "/healthz", "POST", key, challenge, "", 405},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, tc.path, nil)
			request.Header.Set("X-Connie-Challenge", tc.challenge)
			res := httptest.NewRecorder()
			router := app.HTTPRouter(tc.key, nil)
			web.RegisterAssets(router)
			router.ServeHTTP(res, request)
			if res.Header().Get("X-Connie-Instance") != tc.proof || res.Code != tc.status {
				t.Fatal("incorrect managed health response")
			}
		})
	}
	if err := os.Remove(attachments); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Connie-Challenge", challenge)
	resp := httptest.NewRecorder()
	app.HTTPRouter(key, nil).ServeHTTP(resp, req)
	if resp.Code != http.StatusServiceUnavailable || resp.Result().Header.Get("X-Connie-Instance") != want {
		t.Fatalf("failed health probe lost the proof: %d %v", resp.Code, resp.Result().Header)
	}
}

func TestManagedShutdownRejectsHealthProof(t *testing.T) {
	key := strings.Repeat("c", 64)
	challenge := strings.Repeat("d", 64)
	sign := func(domain string) string {
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write([]byte(domain + challenge))
		return hex.EncodeToString(mac.Sum(nil))
	}
	app, _ := openHTTPTestServer(t)
	for _, tc := range []struct {
		method, signature, query string
		status                   int
	}{
		{"GET", sign("stop:"), "", 403},
		{"POST", sign(""), "", 403},
		{"POST", "", "", 403},
		{"POST", sign("stop:"), "", 202},
		{"POST", sign("stop:"), "?", 404},
		{"POST", sign("stop:"), "?x=1", 404},
	} {
		var stopped bool
		router := app.HTTPRouter(key, func() { stopped = true })
		req := httptest.NewRequest(tc.method, "/_connie/shutdown"+tc.query, nil)
		req.Header.Set("X-Connie-Challenge", challenge)
		req.Header.Set("X-Connie-Shutdown", tc.signature)
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		if resp.Code != tc.status || stopped != (tc.status == 202) {
			t.Fatalf("status %d stopped %v", resp.Code, stopped)
		}
		if stopped && resp.Header().Get("X-Connie-Instance") != sign("stopping:") {
			t.Fatal("wrong shutdown response proof")
		}
	}
}

func TestManagedWorkbenchMode(t *testing.T) {
	t.Setenv("CONNIE_HOST_MODE", "mock")
	resp := httptest.NewRecorder()
	app, _ := openHTTPTestServer(t)
	router := app.HTTPRouter(strings.Repeat("a", 64), nil)
	router.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/workbench/host.json", nil))
	if resp.Code != 200 || resp.Header().Get("Cache-Control") != "no-store" ||
		resp.Body.String() != "{\"host_mode\":\"mock\"}\n" {
		t.Fatal("workbench did not expose the managed mock mode")
	}
	for _, path := range []string{"/workbench/host.json?", "/workbench/host.json?x=1", "/workbench/%68ost.json"} {
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, path, nil))
		if resp.Code != http.StatusNotFound {
			t.Errorf("%s returned %d", path, resp.Code)
		}
	}
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/workbench/host.json"},
		{http.MethodPost, "/_connie/shutdown"},
	} {
		resp := httptest.NewRecorder()
		app.ServeHTTP(resp, httptest.NewRequest(route.method, route.path, nil))
		if resp.Code != http.StatusNotFound {
			t.Errorf("unmanaged %s returned %d", route.path, resp.Code)
		}
	}
}
