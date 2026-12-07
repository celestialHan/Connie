package web

import (
	"embed"
	"net/http"

	"github.com/go-chi/chi/v5"
)

//go:embed index.html app.css app.js workbench.html workbench.css workbench.js agent-icons/codex.svg agent-icons/claude.svg agent-icons/trae.svg
//go:embed workbench/routing.js workbench/domain.js workbench/api.js workbench/constants.js
var assets embed.FS

type assetEntry struct {
	file, mediaType string
}

var assetPaths = map[string]assetEntry{
	"/observe/":                         {"index.html", "text/html; charset=utf-8"},
	"/observe/app.css":                  {"app.css", "text/css; charset=utf-8"},
	"/observe/app.js":                   {"app.js", "text/javascript; charset=utf-8"},
	"/workbench/":                       {"workbench.html", "text/html; charset=utf-8"},
	"/workbench/workbench.css":          {"workbench.css", "text/css; charset=utf-8"},
	"/workbench/workbench.js":           {"workbench.js", "text/javascript; charset=utf-8"},
	"/workbench/agent-icons/codex.svg":  {"agent-icons/codex.svg", "image/svg+xml"},
	"/workbench/agent-icons/claude.svg": {"agent-icons/claude.svg", "image/svg+xml"},
	"/workbench/agent-icons/trae.svg":   {"agent-icons/trae.svg", "image/svg+xml"},
	"/workbench/workbench/routing.js":   {"workbench/routing.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/domain.js":    {"workbench/domain.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/api.js":       {"workbench/api.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/constants.js": {"workbench/constants.js", "text/javascript; charset=utf-8"},
}

// RegisterAssets registers the exact asset paths on the server router.
func RegisterAssets(router chi.Router) {
	for path, asset := range assetPaths {
		// Handle all methods to preserve the asset headers and Allow on 405.
		router.HandleFunc(path, asset.serve)
	}
}

func (asset assetEntry) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	csp := "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
	if asset.file == "workbench.html" {
		csp += "; img-src 'self' blob:"
	}
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	data, err := assets.ReadFile(asset.file)
	if err != nil {
		http.Error(w, "observer is unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", asset.mediaType)
	_, _ = w.Write(data)
}
