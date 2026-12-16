package handler

import (
	"connie/internal/server/handler/space"
	"connie/internal/server/httpx"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"regexp"
)

var challengePattern = regexp.MustCompile("^[a-f0-9]{64}$")

func exactURI(uri string, next, fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != uri {
			fallback(w, r)
			return
		}
		next(w, r)
	}
}

func managedShutdown(key string, stop func()) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		challenge := r.Header.Get("X-Connie-Challenge")
		mac := hmac.New(sha256.New, []byte(key))
		_, _ = mac.Write([]byte("stop:" + challenge))
		proof, _ := hex.DecodeString(r.Header.Get("X-Connie-Shutdown"))
		if r.Method != http.MethodPost || !ValidManagedChallenge(challenge) || !hmac.Equal(mac.Sum(nil), proof) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mac.Reset()
		_, _ = mac.Write([]byte("stopping:" + challenge))
		w.Header().Set("X-Connie-Instance", hex.EncodeToString(mac.Sum(nil)))
		w.WriteHeader(http.StatusAccepted)
		stop()
	}
}

func managedHost(w http.ResponseWriter, r *http.Request) {
	mode := os.Getenv("CONNIE_HOST_MODE")
	if mode != "mock" && mode != "real" {
		mode = "unknown"
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{"host_mode": mode})
}

// The challenge proves ownership without sending the instance secret to a
// listener occupying the expected port.
func managedHealth(next http.HandlerFunc, key string) http.HandlerFunc {
	if key == "" {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		challenge := r.Header.Get("X-Connie-Challenge")
		if r.Method == http.MethodGet && r.URL.RequestURI() == "/healthz" && ValidManagedChallenge(challenge) {
			mac := hmac.New(sha256.New, []byte(key))
			_, _ = mac.Write([]byte(challenge))
			w.Header().Set("X-Connie-Instance", hex.EncodeToString(mac.Sum(nil)))
		}
		next(w, r)
	}
}

func ValidManagedChallenge(value string) bool { return challengePattern.MatchString(value) }

const loginHeader = "X-Connie-Session"

// Cookies are shared across localhost ports. The other half of the secret
// remains origin-scoped and must be supplied explicitly by the workbench.
func sessionCookieName(r *http.Request) string {
	_, port, _ := net.SplitHostPort(r.Host)
	return "connie_session_" + port
}

func workbenchSession(r *http.Request) string {
	header := r.Header.Values(loginHeader)
	cookies := r.CookiesNamed(sessionCookieName(r))
	if len(header) != 1 || len(header[0]) != 32 || len(cookies) != 1 {
		return ""
	}
	session := header[0] + cookies[0].Value
	if !ValidManagedChallenge(session) {
		return ""
	}
	return session
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, value string) {
	age := 30 * 24 * 60 * 60
	if value == "" {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookieName(r), Value: value, Path: "/", HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: age})
}

type WorkbenchRequest struct {
	Action     string          `json:"action"`
	Nonce      string          `json:"nonce,omitempty"`
	Credential string          `json:"credential,omitempty"`
	Space      string          `json:"space_id,omitempty"`
	Settings   json.RawMessage `json:"settings,omitempty"`
	Revision   string          `json:"revision,omitempty"`
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !space.IsLoopbackWorkbench(r) || !space.WorkbenchOriginAllowed(r) || !httpx.ContentType(r, "application/json") || len(r.Header.Values("Authorization")) > 0 {
		http.Error(w, "forbidden", 403)
		return
	}
	if s.workbenchLogin == nil {
		httpx.WriteJSON(w, 200, Object{"mode": "local"})
		return
	}
	var req WorkbenchRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	switch req.Action {
	case "codex_save", "codex_settings", "codex_scan", "codex_history", "status", "codex_login", "begin", "finish", "renew", "logout":
	default:
		http.Error(w, "invalid request", 400)
		return
	}
	session := workbenchSession(r)
	result, status := s.workbenchLogin(r.Context(), session, req)
	if status == http.StatusOK {
		switch req.Action {
		case "finish":
			issued, _ := result["session"].(string)
			if !ValidManagedChallenge(issued) {
				httpx.WriteJSON(w, 503, Object{"code": "login_unavailable"})
				return
			}
			setSessionCookie(w, r, issued[32:])
			result = Object{"session": issued[:32]}
		case "renew":
			if session != "" && result["authenticated"] == true {
				setSessionCookie(w, r, session[32:])
			}
		case "logout":
			setSessionCookie(w, r, "")
		}
	}
	httpx.WriteJSON(w, status, result)
}

func (s *Server) checkLogin(w http.ResponseWriter, r *http.Request) int {
	session := workbenchSession(r)
	if session != "" {
		result, status := s.workbenchLogin(r.Context(), session, WorkbenchRequest{Action: "status"})
		if status == 200 && result["authenticated"] == true {
			return http.StatusOK
		}
		if status >= 500 {
			httpx.WriteJSON(w, 503, Object{"code": "login_unavailable"})
			return http.StatusServiceUnavailable
		}
	}
	httpx.WriteJSON(w, 401, Object{"code": "login_required"})
	return http.StatusUnauthorized
}
