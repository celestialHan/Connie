package identity

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connie/internal/pkg/privatefs"
	"github.com/golang-jwt/jwt/v5"
)

func TestGoogleLogin(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	if g, err := LoadGoogle(home); g != nil || err != nil {
		t.Fatal("unexpected login")
	}
	path := filepath.Join(home, "config", "google.json")
	if err := privatefs.WriteJSON(path, map[string]string{"client_id": "test.apps.googleusercontent.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGoogle(home); err == nil {
		t.Fatal("missing owner")
	}
	if err := privatefs.WriteJSON(path, map[string]string{"client_id": "test.apps.googleusercontent.com", "owner_gmail": "test@gmail.com"}); err != nil {
		t.Fatal(err)
	}
	g, err := LoadGoogle(home)
	if err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g.key = func(ctx context.Context, kid string) (*rsa.PublicKey, error) { return &key.PublicKey, nil }
	sign := func(nonce string, overrides jwt.MapClaims) string {
		now := time.Now()
		claims := jwt.MapClaims{"sub": "user", "iss": "https://accounts.google.com", "aud": g.ClientID, "nonce": nonce, "email": g.Email, "email_verified": true, "iat": now.Unix(), "exp": now.Add(time.Minute).Unix()}
		for k, v := range overrides {
			claims[k] = v
		}
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		token.Header["kid"] = "local"
		s, err := token.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for field, value := range (jwt.MapClaims{"sub": "", "iss": "untrusted", "aud": "wrong", "azp": "other", "nonce": "replay", "exp": 1, "email_verified": false, "email": "other@gmail.com"}) {
		nonce := g.Begin()
		if g.Finish(t.Context(), nonce, sign(nonce, jwt.MapClaims{field: value})) != "" {
			t.Fatalf("accepted %s", field)
		}
	}
	now := time.Now().Add(-29 * 24 * time.Hour)
	g.now = func() time.Time { return now }
	nonce := g.Begin()
	token := sign(nonce, nil)
	session := g.Finish(t.Context(), nonce, token)
	if session == "" || !g.Active(session) || g.Active(token) || g.Finish(t.Context(), nonce, token) != "" {
		t.Fatal("session or replay")
	}
	keys := NewApprovalKeys(home, origin)
	keys.Login = g
	op := Operation{Space: "space", ID: "pending", Action: "spawn", Request: "req"}
	if _, err := keys.Verify(op, nil); err == nil {
		t.Fatal("unauthenticated")
	}
	if opts, err := keys.Verify(op, &Proof{Session: session}); err != nil || opts != nil {
		t.Fatal("authenticated")
	}
	raw, err := os.ReadFile(g.sessionPath)
	if err != nil || strings.Contains(string(raw), session) || strings.Contains(string(raw), token) || !strings.Contains(string(raw), digest(session)) {
		t.Fatal("expected only the session digest")
	}
	reload := func() *GoogleLogin {
		t.Helper()
		loaded, err := LoadGoogle(home)
		if err != nil {
			t.Fatal(err)
		}
		loaded.now = func() time.Time { return now }
		return loaded
	}
	otherNonce := g.Begin()
	other := g.Finish(t.Context(), otherNonce, sign(otherNonce, nil))
	g = reload()
	now = now.Add(29 * 24 * time.Hour)
	if !g.Active(session) || !g.Active(other) {
		t.Fatal("browser sessions lost after restart")
	}
	if ok, err := g.Renew(session); !ok || err != nil {
		t.Fatal("renewal failed")
	}
	g = reload()
	now = now.Add(24 * time.Hour)
	if g.Active(other) {
		t.Fatal("status extended the session")
	}
	if ok, err := g.Renew(other); ok || err != nil {
		t.Fatal("expired session revived")
	}
	now = now.Add(29*24*time.Hour - time.Second)
	if !g.Active(session) {
		t.Fatal("renewal lost on restart")
	}
	now = now.Add(time.Second)
	if g.Active(session) {
		t.Fatal("renewed session did not expire")
	}
	g.now = time.Now
	g.key = func(ctx context.Context, kid string) (*rsa.PublicKey, error) { return &key.PublicKey, nil }
	nonce = g.Begin()
	session = g.Finish(t.Context(), nonce, sign(nonce, nil))
	keys.Login = g
	sessionPath := g.sessionPath
	g.sessionPath = filepath.Join(home, "missing", "sessions.json")
	if g.Logout(session) == nil || !g.Active(session) || !reload().Active(session) {
		t.Fatal("failed logout changed the session")
	}
	g.sessionPath = sessionPath
	if !g.Active(session) || g.Logout(session) != nil {
		t.Fatal("logout failed")
	}
	if _, err := keys.Verify(op, &Proof{Session: session}); err == nil || reload().Active(session) {
		t.Fatal("logged out session retained")
	}
	nonce = g.Begin()
	session = g.Finish(t.Context(), nonce, sign(nonce, nil))
	if !g.Active(session) {
		t.Fatal("missing active session")
	}
	if err := privatefs.WriteJSON(path, map[string]string{"client_id": g.ClientID, "owner_sub": "changed"}); err != nil {
		t.Fatal(err)
	}
	if len(reload().sessions) != 0 {
		t.Fatal("old owner's session retained")
	}
}
