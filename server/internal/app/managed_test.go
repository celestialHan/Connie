package app

import (
	"connie/server/internal/diag"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedHealthProof(t *testing.T) {
	key := strings.Repeat("a", 64)
	challenge := strings.Repeat("b", 64)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(challenge))
	want := hex.EncodeToString(mac.Sum(nil))
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"ok":true}`))
	})
	for _, tc := range []struct {
		name, path, method, key, challenge, proof string
	}{
		{"owned", "/healthz", "GET", key, challenge, want},
		{"unmanaged", "/healthz", "GET", "", challenge, ""},
		{"malformed", "/healthz", "GET", key, "123", ""},
		{"malformed_path", "/healthz?probe", "GET", key, challenge, ""},
		{"observer", "/observe/", "GET", key, challenge, ""},
		{"wrong_method", "/healthz", "POST", key, challenge, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, tc.path, nil)
			request.Header.Set("X-Connie-Challenge", tc.challenge)
			res := httptest.NewRecorder()
			managedHandler(next, tc.key).ServeHTTP(res, request)
			if res.Header().Get("X-Connie-Instance") != tc.proof || res.Code != 200 || res.Body.String() != `{"ok":true}` {
				t.Fatal("incorrect managed health response")
			}
		})
	}
}

func TestManagedLogRotationAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.log")
	logger := &diag.ManagedLog{Path: path}
	before := strings.Repeat("a", diag.MaxLogBytes)
	if _, err := logger.Write([]byte(before)); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Write([]byte("next")); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{path: "next", path + ".1": before} {
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("invalid managed log permissions: %v", err)
		}
		content, err := os.ReadFile(file)
		if err != nil || string(content) != want {
			t.Fatalf("invalid managed log contents: %v", err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".1", path); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Write([]byte("do not follow")); err == nil {
		t.Fatal("managed log followed a symlink")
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
	for _, tc := range []struct {
		method, signature string
		status            int
	}{
		{"GET", sign("stop:"), 403},
		{"POST", sign(""), 403},
		{"POST", "", 403},
		{"POST", sign("stop:"), 202},
	} {
		var stopped bool
		handler := managedHandler(http.NotFoundHandler(), key, func() { stopped = true })
		req := httptest.NewRequest(tc.method, "/_connie/shutdown", nil)
		req.Header.Set("X-Connie-Challenge", challenge)
		req.Header.Set("X-Connie-Shutdown", tc.signature)
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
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
	handler := managedHandler(http.NotFoundHandler(), strings.Repeat("a", 64))
	handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/workbench/host.json", nil))
	if resp.Code != 200 || resp.Header().Get("Cache-Control") != "no-store" ||
		resp.Body.String() != "{\"host_mode\":\"mock\"}\n" {
		t.Fatal("workbench did not expose the managed mock mode")
	}
}
