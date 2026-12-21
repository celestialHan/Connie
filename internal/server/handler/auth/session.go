package auth

import (
	"context"
	"net"
	"net/http"

	"connie/internal/protocol"
	"connie/internal/server/model"
	authservice "connie/internal/server/service/auth"
)

type Request = authservice.Request
type Login func(ctx context.Context, session string, req Request) (model.Object, int)

const LoginHeader = "X-Connie-Session"

// Cookies are shared across localhost ports. The other half of the secret
// remains origin-scoped and must be supplied explicitly by the workbench.
func sessionCookieName(r *http.Request) string {
	_, port, _ := net.SplitHostPort(r.Host)
	return "connie_session_" + port
}

func workbenchSession(r *http.Request) string {
	header := r.Header.Values(LoginHeader)
	cookies := r.CookiesNamed(sessionCookieName(r))
	if len(header) != 1 || len(header[0]) != 32 || len(cookies) != 1 {
		return ""
	}
	session := header[0] + cookies[0].Value
	if !protocol.ValidHash(session) {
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

// RequireSession rechecks identity before issuing a privileged device call.
func (login Login) RequireSession(r *http.Request) (model.Object, int) {
	if session := workbenchSession(r); login != nil && session != "" {
		result, status := login(r.Context(), session, Request{Action: "status"})
		if status != http.StatusOK || result["authenticated"] == true {
			return result, status
		}
	}
	return model.Object{"code": "login_required"}, http.StatusUnauthorized
}

// CheckLogin maps login failures to the public collaboration API errors.
func (login Login) CheckLogin(r *http.Request) (model.Object, int) {
	_, status := login.RequireSession(r)
	if status == http.StatusOK {
		return nil, 0
	}
	if status >= 500 {
		return model.Object{"code": "login_unavailable"}, http.StatusServiceUnavailable
	}
	return model.Object{"code": "login_required"}, http.StatusUnauthorized
}

func IsLoginAction(action string) bool {
	switch action {
	case "begin", "finish", "renew", "logout", "status":
		return true
	}
	return false
}

func (login Login) Handle(w http.ResponseWriter, r *http.Request, req Request) (model.Object, int) {
	session := workbenchSession(r)
	result, status := login(r.Context(), session, req)
	if status == http.StatusOK {
		switch req.Action {
		case "finish":
			issued, _ := result["session"].(string)
			if !protocol.ValidHash(issued) {
				return model.Object{"code": "login_unavailable"}, http.StatusServiceUnavailable
			}
			setSessionCookie(w, r, issued[32:])
			result = model.Object{"session": issued[:32]}
		case "renew":
			if session != "" && result["authenticated"] == true {
				setSessionCookie(w, r, session[32:])
			}
		case "logout":
			setSessionCookie(w, r, "")
		}
	}
	return result, status
}
