package web

import (
	"embed"
	"net/http"

	"github.com/go-chi/chi/v5"
)

//go:embed login.html workbench.html workbench.css workbench.js agent-icons/codex.svg agent-icons/claude.svg agent-icons/trae.svg
//go:embed workbench/*.js
//go:embed workbench/marked-license.txt
var assets embed.FS

type assetEntry struct {
	file, mediaType string
}

var assetPaths = map[string]assetEntry{
	"/workbench/":                                {"workbench.html", "text/html; charset=utf-8"},
	"/workbench/workbench.css":                   {"workbench.css", "text/css; charset=utf-8"},
	"/workbench/login/":                          {"login.html", "text/html; charset=utf-8"},
	"/workbench/workbench/codex-settings.js":     {"workbench/codex-settings.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/login.js":              {"workbench/login.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench.js":                    {"workbench.js", "text/javascript; charset=utf-8"},
	"/workbench/agent-icons/codex.svg":           {"agent-icons/codex.svg", "image/svg+xml"},
	"/workbench/agent-icons/claude.svg":          {"agent-icons/claude.svg", "image/svg+xml"},
	"/workbench/agent-icons/trae.svg":            {"agent-icons/trae.svg", "image/svg+xml"},
	"/workbench/workbench/api.js":                {"workbench/api.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/appearance.js":         {"workbench/appearance.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/approval.js":           {"workbench/approval.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/composer-editor.js":    {"workbench/composer-editor.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/composer-mentions.js":  {"workbench/composer-mentions.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/composer.js":           {"workbench/composer.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/constants.js":          {"workbench/constants.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/conversation-cards.js": {"workbench/conversation-cards.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/conversation.js":       {"workbench/conversation.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/deliveries.js":         {"workbench/deliveries.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/dialogs.js":            {"workbench/dialogs.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/dom.js":                {"workbench/dom.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/domain.js":             {"workbench/domain.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/editor-dom.js":         {"workbench/editor-dom.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/editor-selection.js":   {"workbench/editor-selection.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/members.js":            {"workbench/members.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/markdown.js":           {"workbench/markdown.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/marked.js":             {"workbench/marked.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/marked-license.txt":    {"workbench/marked-license.txt", "text/plain; charset=utf-8"},
	"/workbench/workbench/polling.js":            {"workbench/polling.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/preferences.js":        {"workbench/preferences.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/render.js":             {"workbench/render.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/routing.js":            {"workbench/routing.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/session-picker.js":     {"workbench/session-picker.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/session-state.js":      {"workbench/session-state.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/settings.js":           {"workbench/settings.js", "text/javascript; charset=utf-8"},
	"/workbench/workbench/tasks.js":              {"workbench/tasks.js", "text/javascript; charset=utf-8"},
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
	if asset.file == "login.html" {
		csp = "default-src 'none'; script-src 'self' https://accounts.google.com/gsi/client; frame-src https://accounts.google.com/gsi/; style-src 'self' https://accounts.google.com/gsi/style; connect-src 'self' https://accounts.google.com/gsi/; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")
	}
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if asset.file == "login.html" {
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	}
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
		http.Error(w, "asset is unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", asset.mediaType)
	_, _ = w.Write(data)
}
