package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connie/internal/server/handler"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

func TestRunRequiresMessageAttachmentsDirectory(t *testing.T) {
	t.Setenv("CONNIE_MANAGED_INSTANCE", "")
	root := t.TempDir()
	config := filepath.Join(root, "config.json")
	raw, err := os.ReadFile("../../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, raw, 0600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	args := []string{"--listen", "missing-port", "--db", filepath.Join(root, "server.db"),
		"--config", config}
	if reason := run(args, logger); reason != "arguments" {
		t.Fatalf("missing message-attachments: %q", reason)
	}
	cfg, reason := parseArgs(append(args, "--message-attachments", filepath.Join(root, "attachments")))
	if cfg == nil || reason != "" {
		t.Fatalf("example config: %q", reason)
	}
}

func openHTTPTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	cfg, err := ParseConfig([]byte(`{"collab_credentials":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	attachments := filepath.Join(root, "attachments")
	app, err := Open(cfg, filepath.Join(root, "server.db"), attachments, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	return app, attachments
}

func TestDaemonEventStreamChecksCredentials(t *testing.T) {
	root := t.TempDir()
	rules := coordination.NewRules()
	registry := coordination.Registry{
		rules.Digest([]byte("user-a")):   {"role": "user", "subject": "owner"},
		rules.Digest([]byte("daemon-a")): {"role": "daemon", "subject": "daemon-a", "daemon_id": "daemon-a", "owner_id": "owner"},
	}
	app, err := Open(registry, filepath.Join(root, "server.db"), filepath.Join(root, "attachments"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	for _, tc := range []struct {
		daemon, secret string
		want           error
	}{
		{"daemon-a", "user-a", model.Forbidden},
		{"daemon-b", "daemon-a", model.Forbidden},
		{"daemon-a", "daemon-a", nil},
	} {
		if _, err := app.coord.ReadEvents(t.Context(), tc.daemon, tc.secret, 0); err != tc.want {
			t.Errorf("read %s with %s: got %v, want %v", tc.daemon, tc.secret, err, tc.want)
		}
	}
}

func TestEmbeddedServerExcludesManagementRoutes(t *testing.T) {
	app, _ := openHTTPTestServer(t)
	// Registering a listener must not change what the same app serves in-process.
	listener := app.newHTTPServer(strings.Repeat("a", 64), func() { t.Fatal("unexpected shutdown") }).Handler
	w := httptest.NewRecorder()
	listener.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("listener health status = %d", w.Code)
	}
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/healthz"},
		{http.MethodGet, "/workbench/"},
		{http.MethodPost, "/workbench/session"},
		{http.MethodGet, "/workbench/host.json"},
		{http.MethodPost, "/_connie/shutdown"},
	} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(route.method, route.path, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("embedded %s %s returned %d", route.method, route.path, w.Code)
		}
	}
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
		{"workbench", "/workbench/", "GET", key, challenge, "", 200},
		{"wrong_method", "/healthz", "POST", key, challenge, "", 405},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, tc.path, nil)
			request.Header.Set("X-Connie-Challenge", tc.challenge)
			res := httptest.NewRecorder()
			router := app.newHTTPServer(tc.key, nil).Handler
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
	app.newHTTPServer(key, nil).Handler.ServeHTTP(resp, req)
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
		router := app.newHTTPServer(key, func() { stopped = true }).Handler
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
	router := app.newHTTPServer(strings.Repeat("a", 64), nil).Handler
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
		app.newHTTPServer("", nil).Handler.ServeHTTP(resp, httptest.NewRequest(route.method, route.path, nil))
		if resp.Code != http.StatusNotFound {
			t.Errorf("unmanaged %s returned %d", route.path, resp.Code)
		}
	}
}

func TestHealthChecksMessageAttachmentsDirectory(t *testing.T) {
	app, attachments := openHTTPTestServer(t)
	router := app.newHTTPServer("", nil).Handler
	check := func(want int) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if w.Code != want {
			t.Fatalf("health status = %d, want %d", w.Code, want)
		}
	}
	check(http.StatusOK)
	// A regular file at the directory path prevents a probe even when run as root.
	if err := os.Remove(attachments); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(attachments, nil, 0600); err != nil {
		t.Fatal(err)
	}
	check(http.StatusServiceUnavailable)
}

func TestWorkbenchSessionRoute(t *testing.T) {
	app, _ := openHTTPTestServer(t)
	key := strings.Repeat("a", 64)
	const origin = "http://localhost:8788"
	for _, tc := range []struct {
		key, path, origin string
		want              int
	}{
		{"", "/workbench/session", origin, http.StatusNotFound},
		{key, "/workbench/session", origin, http.StatusOK},
		{key, "/workbench/session?", origin, http.StatusNotFound},
		{key, "/workbench/%73ession", origin, http.StatusNotFound},
		{key, "/workbench/session", "http://localhost:8787", http.StatusForbidden},
	} {
		r := httptest.NewRequest(http.MethodPost, origin+tc.path, nil)
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Content-Type", "application/json")
		ctx := handler.ListenerContext(r.Context(), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		w := httptest.NewRecorder()
		app.newHTTPServer(tc.key, nil).Handler.ServeHTTP(w, r.WithContext(ctx))
		if w.Code != tc.want {
			t.Errorf("session %s from %s: got %d, want %d", tc.path, tc.origin, w.Code, tc.want)
		}
	}
}

func TestStartupConfig(t *testing.T) {
	hash := strings.Repeat("a", 64)
	user := `{"role":"user","subject":"local-user","bearer_hash":"` + hash + `","bearer_segments":1}`
	valid := `{"collab_credentials":[` + user + `]}`
	legacy := `{"mock":false,"fixture_bearer":"disabled","executors":[],"mock_sources":[],"artifact_media_types":["text/plain"],` + valid[1:]
	for _, raw := range []string{valid, legacy} {
		cfg, err := ParseConfig([]byte(raw))
		if err != nil || len(cfg) != 1 || cfg[hash]["subject"] != "local-user" {
			t.Fatalf("expected managed credential: %v", err)
		}
	}
	for _, bad := range []string{
		`{}`, `{"collab_credentials":null}`, `{"collab_credentials":[{}]}`,
		`{"collab_credentials":[` + user + `,` + user + `]}`,
		`{"collab_credentials":[],"collab_credentials":[]}`,
		`{"collab_credentials":[],"unknown":true}`,
		strings.Replace(legacy, "false", "true", 1),
		strings.Replace(legacy, `"executors":[]`, `"executors":[{}]`, 1),
		strings.TrimSuffix(legacy, "}") + `,"unknown":true}`,
	} {
		if _, err := ParseConfig([]byte(bad)); err == nil {
			t.Errorf("accepted invalid config %q", bad)
		}
	}
}

func TestStartupConfigDeviceOwnership(t *testing.T) {
	hash := strings.Repeat("b", 64)
	raw := `{"collab_credentials":[{"bearer_hash":"` + hash + `","role":"daemon","subject":"controller",
		"owner_id":"local-user","daemon_id":"paired","scope":{"directories":["/workspace"],"actions":["edit"]}}]}`
	registry, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !coordination.NewRules().OwnsDevice(registry, "paired") || coordination.NewRules().OwnsDevice(registry, "other") {
		t.Fatal("expected only the configured local device")
	}
	if _, ok := registry[hash]["bearer_hash"]; ok {
		t.Fatal("registration retained its bearer lookup key")
	}
	registry[hash]["owner_id"] = "other-user"
	if coordination.NewRules().OwnsDevice(registry, "paired") {
		t.Fatal("another owner's device accepted")
	}
}
