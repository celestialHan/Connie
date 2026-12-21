package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"connie/internal/infra/privatefs"

	"github.com/golang-jwt/jwt/v5"
)

var errInvalidProof = errors.New("invalid Google credential")

func secret() string {
	var key [32]byte
	rand.Read(key[:])
	return hex.EncodeToString(key[:])
}

// A public OAuth client identifies Connie. Only the private installation
// configuration determines which Google account owns this workspace.
type googleLogin struct {
	ClientID string `json:"client_id"`
	Subject  string `json:"owner_sub"`
	Email    string `json:"owner_gmail"`

	mu          sync.Mutex
	nonces      map[string]time.Time
	sessions    map[string]time.Time
	sessionPath string
	scope       string
	now         func() time.Time
	key         func(ctx context.Context, kid string) (*rsa.PublicKey, error)
}

func loadGoogle(home string) (*googleLogin, error) {
	path := filepath.Join(home, "config", "google.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	g := &googleLogin{nonces: make(map[string]time.Time), sessions: make(map[string]time.Time), key: googleKey}
	if privatefs.ReadJSON(path, g) != nil || !strings.HasSuffix(g.ClientID, ".apps.googleusercontent.com") ||
		(g.Subject == "") == (g.Email == "") || g.Email != "" && !strings.HasSuffix(strings.ToLower(g.Email), "@gmail.com") {
		return nil, errors.New("invalid private Google login configuration")
	}
	g.now = time.Now
	g.sessionPath = filepath.Join(home, "config", "workbench-sessions.json")
	g.scope = digest(g.ClientID + "\x00" + g.Subject + "\x00" + strings.ToLower(g.Email))
	var saved sessionFile
	if err := privatefs.ReadJSON(g.sessionPath, &saved); errors.Is(err, os.ErrNotExist) {
		return g, nil
	} else if err != nil {
		return nil, err
	}
	if saved.Scope == g.scope {
		now := g.now()
		for key, expiry := range saved.Sessions {
			if now.Before(expiry) && !expiry.After(now.Add(sessionLifetime)) {
				g.sessions[key] = expiry
			}
		}
	}
	if saved.Scope != g.scope || len(saved.Sessions) != len(g.sessions) {
		if err := g.save(g.sessions); err != nil {
			return nil, err
		}
	}
	return g, nil
}

func googleKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.googleapis.com/oauth2/v1/certs", nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{Timeout: 5 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var certs map[string]string
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 128<<10)).Decode(&certs) != nil {
		return nil, errInvalidProof
	}
	block, _ := pem.Decode([]byte(certs[kid]))
	if block == nil {
		return nil, errInvalidProof
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errInvalidProof
	}
	return key, nil
}

type googleClaims struct {
	jwt.RegisteredClaims
	Nonce    string `json:"nonce"`
	Email    string `json:"email"`
	Verified bool   `json:"email_verified"`
	Party    string `json:"azp"`
}

func (g *googleLogin) validToken(ctx context.Context, raw, nonce string) bool {
	var claims googleClaims
	token, err := jwt.ParseWithClaims(raw, &claims, func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)
		if kid == "" || len(kid) > 128 {
			return nil, errInvalidProof
		}
		return g.key(ctx, kid)
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithAudience(g.ClientID), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil || !token.Valid || claims.Subject == "" || claims.Nonce != nonce || claims.IssuedAt == nil ||
		claims.Issuer != "accounts.google.com" && claims.Issuer != "https://accounts.google.com" ||
		len(claims.Audience) != 1 || claims.Party != "" && claims.Party != g.ClientID {
		return false
	}
	if g.Subject != "" {
		return claims.Subject == g.Subject
	}
	return claims.Verified && strings.EqualFold(claims.Email, g.Email)
}

const sessionLifetime = 30 * 24 * time.Hour

type sessionFile struct {
	Scope    string               `json:"scope"`
	Sessions map[string]time.Time `json:"sessions"`
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// Caller holds mu after startup. Publish a change only once it is durable.
func (g *googleLogin) save(sessions map[string]time.Time) error {
	if err := privatefs.WriteJSON(g.sessionPath, sessionFile{Scope: g.scope, Sessions: sessions}); err != nil {
		return err
	}
	g.sessions = sessions
	return nil
}

func (g *googleLogin) active(session string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.now().Before(g.sessions[digest(session)])
}

func (g *googleLogin) begin() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	for _, entries := range []map[string]time.Time{g.nonces, g.sessions} {
		for key, expiry := range entries {
			if !now.Before(expiry) {
				delete(entries, key)
			}
		}
	}
	if len(g.nonces) >= 64 {
		return ""
	}
	nonce := secret()
	g.nonces[nonce] = now.Add(5 * time.Minute)
	return nonce
}

func (g *googleLogin) finish(ctx context.Context, nonce, credential string) string {
	g.mu.Lock()
	expiry := g.nonces[nonce]
	delete(g.nonces, nonce)
	g.mu.Unlock()
	if !g.now().Before(expiry) || !g.validToken(ctx, credential, nonce) {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.now().Before(expiry) || ctx.Err() != nil || len(g.sessions) >= 64 {
		return ""
	}
	session := secret()
	sessions := maps.Clone(g.sessions)
	sessions[digest(session)] = g.now().Add(sessionLifetime)
	if g.save(sessions) != nil {
		return ""
	}
	return session
}

func (g *googleLogin) renew(session string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	key, now := digest(session), g.now()
	if !now.Before(g.sessions[key]) {
		return false, nil
	}
	sessions := maps.Clone(g.sessions)
	sessions[key] = now.Add(sessionLifetime)
	if err := g.save(sessions); err != nil {
		return false, err
	}
	return true, nil
}

func (g *googleLogin) logout(session string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := digest(session)
	if _, ok := g.sessions[key]; !ok {
		return nil
	}
	sessions := maps.Clone(g.sessions)
	delete(sessions, key)
	return g.save(sessions)
}
