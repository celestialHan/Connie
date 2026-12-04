package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestWorkbenchAndObserverAssets(t *testing.T) {
	handler := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "fallback", http.StatusNotFound)
	}))
	for _, asset := range []struct{ path, file, mediaType string }{
		{"/workbench/", "workbench.html", "text/html; charset=utf-8"},
		{"/workbench/workbench.css", "workbench.css", "text/css; charset=utf-8"},
		{"/workbench/workbench.js", "workbench.js", "text/javascript; charset=utf-8"},
		{"/workbench/agent-icons/codex.svg", "agent-icons/codex.svg", "image/svg+xml"},
		{"/workbench/agent-icons/claude.svg", "agent-icons/claude.svg", "image/svg+xml"},
		{"/workbench/agent-icons/trae.svg", "agent-icons/trae.svg", "image/svg+xml"},
		{"/observe/", "index.html", "text/html; charset=utf-8"},
		{"/observe/app.css", "app.css", "text/css; charset=utf-8"},
		{"/observe/app.js", "app.js", "text/javascript; charset=utf-8"},
	} {
		t.Run(asset.path, func(t *testing.T) {
			want, err := os.ReadFile(asset.file)
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest("GET", asset.path, nil))
			if w.Code != 200 || w.Body.String() != string(want) {
				t.Fatal("asset did not match the embedded file", w.Code)
			}
			csp := "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
			if asset.path == "/workbench/" {
				csp += "; img-src 'self' blob:"
			}
			for name, expected := range map[string]string{
				"Content-Type": asset.mediaType, "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer",
				"Content-Security-Policy": csp,
			} {
				if got := w.Header().Get(name); got != expected {
					t.Errorf("%s = %q, want %q", name, got, expected)
				}
			}
		})
	}
	for _, path := range []string{"/workbench", "/workbench/../index.html", "/workbench/index.html", "/workbench/missing", "/workbench/%77orkbench.js", "/workbench/agent-icons/missing.svg", "/observe/workbench.js"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 404 || w.Body.String() != "fallback\n" {
			t.Errorf("%s did not fall through: %d", path, w.Code)
		}
	}
	for _, path := range []string{"/workbench/", "/observe/"} {
		for _, tc := range []struct {
			method, query, body string
			status              int
		}{
			{"HEAD", "", "", 405}, {"POST", "", "", 405}, {"GET", "?", "", 400},
			{"GET", "?x=1", "", 400}, {"GET", "", "body", 400},
		} {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(tc.method, path+tc.query, strings.NewReader(tc.body)))
			if w.Code != tc.status || tc.status == 405 && w.Header().Get("Allow") != "GET" {
				t.Errorf("%s %s%s returned %d, want %d", tc.method, path, tc.query, w.Code, tc.status)
			}
		}
	}
}
