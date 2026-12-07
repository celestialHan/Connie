package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestWorkbenchAndObserverAssets(t *testing.T) {
	handler := chi.NewRouter()
	RegisterAssets(handler)
	handler.NotFound(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "fallback", http.StatusNotFound)
	})
	for _, asset := range []struct{ path, file, mediaType string }{
		{"/workbench/", "workbench.html", "text/html; charset=utf-8"},
		{"/workbench/workbench.css", "workbench.css", "text/css; charset=utf-8"},
		{"/workbench/workbench.js", "workbench.js", "text/javascript; charset=utf-8"},
		{"/workbench/workbench/routing.js", "workbench/routing.js", "text/javascript; charset=utf-8"},
		{"/workbench/workbench/domain.js", "workbench/domain.js", "text/javascript; charset=utf-8"},
		{"/workbench/workbench/api.js", "workbench/api.js", "text/javascript; charset=utf-8"},
		{"/workbench/workbench/constants.js", "workbench/constants.js", "text/javascript; charset=utf-8"},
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
	for _, path := range []string{
		"/workbench", "/workbench/../index.html", "/workbench/index.html", "/workbench/missing",
		"/workbench/%77orkbench.js", "/workbench/agent-icons/missing.svg", "/observe/workbench.js",
		"/workbench/workbench/missing.js", "/workbench/workbench/../app.js", "/observe/workbench/routing.js",
		"/workbench/workbench/test-helpers.mjs", "/workbench/workbench/routing-api.test.mjs",
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 404 || w.Body.String() != "fallback\n" {
			t.Errorf("%s did not fall through: %d", path, w.Code)
		}
	}
	for _, path := range []string{"/workbench/", "/observe/", "/workbench/workbench/routing.js"} {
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

func TestWorkbenchModuleWhitelist(t *testing.T) {
	entries, err := os.ReadDir("workbench")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".js") {
			continue
		}
		file := path.Join("workbench", entry.Name())
		if assetPaths["/workbench/"+file].file != file {
			t.Errorf("%s is missing from the asset whitelist", file)
		}
		if _, err := assets.ReadFile(file); err != nil {
			t.Error(err)
		}
	}
	err = fs.WalkDir(assets, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(name, ".mjs") {
			t.Errorf("unexpected embedded test module %s", name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
