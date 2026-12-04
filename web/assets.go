package web

import (
	"embed"
	"net/http"
)

//go:embed index.html app.css app.js workbench.html workbench.css workbench.js agent-icons/codex.svg agent-icons/claude.svg agent-icons/trae.svg
var assets embed.FS

// Handler mounts the observer and workbench UIs without routing other paths into the asset FS.
func Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var file, mediaType string
		switch r.URL.EscapedPath() {
		case "/observe/":
			file, mediaType = "index.html", "text/html; charset=utf-8"
		case "/observe/app.css":
			file, mediaType = "app.css", "text/css; charset=utf-8"
		case "/observe/app.js":
			file, mediaType = "app.js", "text/javascript; charset=utf-8"
		case "/workbench/":
			file, mediaType = "workbench.html", "text/html; charset=utf-8"
		case "/workbench/workbench.css":
			file, mediaType = "workbench.css", "text/css; charset=utf-8"
		case "/workbench/workbench.js":
			file, mediaType = "workbench.js", "text/javascript; charset=utf-8"
		case "/workbench/agent-icons/codex.svg":
			file, mediaType = "agent-icons/codex.svg", "image/svg+xml"
		case "/workbench/agent-icons/claude.svg":
			file, mediaType = "agent-icons/claude.svg", "image/svg+xml"
		case "/workbench/agent-icons/trae.svg":
			file, mediaType = "agent-icons/trae.svg", "image/svg+xml"
		default:
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		csp := "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
		if file == "workbench.html" {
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
		data, err := assets.ReadFile(file)
		if err != nil {
			http.Error(w, "observer is unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", mediaType)
		_, _ = w.Write(data)
	})
}
