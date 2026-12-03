package handler

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/httpx"
	"connie/internal/server/model"
)

const (
	ObserverProductionScope  = "production"
	observerCookie           = "__Host-connie_observer"
	observerSessionTTL       = 15 * time.Minute
	observerSnapshotTTL      = 5 * time.Minute
	observerMaxSessions      = 64
	observerMaxSnapshots     = 32
	observerMaxCursors       = 2048
	observerSessionSnapshots = 4
	observerSessionCursors   = 128
	observerMaxBytes         = 8 << 20
	observerMaxRows          = 4096
	observerMaxState         = 8 << 20
	observerMaxLoginBody     = 2048
)

var (
	observerUnauthorized  = &model.ResponseError{Status: 401, Code: "unauthorized", Message: "observer authentication required"}
	observerForbidden     = &model.ResponseError{Status: 403, Code: "forbidden", Message: "request is outside the observer scope"}
	observerInvalidCursor = &model.ResponseError{Status: 400, Code: "invalid_cursor", Message: "observer cursor is invalid"}
	observerExpired       = &model.ResponseError{Status: 410, Code: "cursor_expired", Message: "observer snapshot has expired"}
	observerDisabled      = &model.ResponseError{Status: 503, Code: "observer_disabled", Message: "observer is unavailable"}
	observerThrottled     = &model.ResponseError{Status: 429, Code: "throttled", Message: "too many observer authentication attempts"}
)

// ObserverConfig is injected by the trusted host. ProductionConnected must
// reflect an explicit integration decision, independent of database contents.
type ObserverConfig struct {
	CredentialDigest    [sha256.Size]byte
	Origin              string
	Scope               string
	ProductionConnected bool
}

type observerState struct {
	mu               sync.Mutex
	generation       uint64
	tagKey           [sha256.Size]byte
	pending          map[string]int
	pendingTotal     int
	expiredSnapshots map[string]*observerSnapshot
	expiredCursors   map[string]*observerSnapshot
	config           ObserverConfig
	sessions         map[string]time.Time
	snapshots        map[string]*observerSnapshot
	cursors          map[string]observerCursor
	bytes            int
	failures         int
	resetAt          time.Time
}

// SetObserverConfig atomically replaces the policy. A change invalidates all
// sessions and snapshots. A missing field disables the observer.
func (s *Server) SetObserverConfig(config *ObserverConfig) error {
	var next ObserverConfig
	if config != nil && config.CredentialDigest != ([sha256.Size]byte{}) && config.Origin != "" && config.Scope != "" {
		next = *config
		u, err := url.Parse(next.Origin)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
			next.Origin != "https://"+u.Host || len(next.Origin) > 255 || next.Scope != ObserverProductionScope {
			return errors.New("invalid observer policy")
		}
		if observerDigestMatches(next.CredentialDigest, s.config.fixture) {
			return errors.New("observer credential must be independent")
		}
		for bearer := range s.config.executors {
			if observerDigestMatches(next.CredentialDigest, bearer) {
				return errors.New("observer credential must be independent")
			}
		}
	}
	o := &s.observer
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.config != next {
		o.config = next
		o.generation++
		o.tagKey = [sha256.Size]byte{}
		if next.Scope != "" {
			rand.Read(o.tagKey[:])
		}
		o.expiredSnapshots = make(map[string]*observerSnapshot)
		o.expiredCursors = make(map[string]*observerSnapshot)
		if o.pending == nil {
			o.pending = make(map[string]int)
		}
		o.sessions = make(map[string]time.Time)
		o.snapshots = make(map[string]*observerSnapshot)
		o.cursors = make(map[string]observerCursor)
		o.bytes, o.failures = 0, 0
		o.resetAt = time.Time{}
	}
	return nil
}

func observerDigestMatches(expected [sha256.Size]byte, candidate string) bool {
	actual := sha256.Sum256([]byte(candidate))
	return subtle.ConstantTimeCompare(actual[:], expected[:]) == 1
}

func (o *observerState) clean(now time.Time) {
	for token, exp := range o.sessions {
		if !now.Before(exp) {
			delete(o.sessions, token)
		}
	}
	for key, snap := range o.expiredSnapshots {
		if !now.Before(snap.at.Add(2 * observerSnapshotTTL)) {
			o.dropExpired(key, snap)
		}
	}
	for key, snap := range o.snapshots {
		if now.Before(snap.at.Add(observerSnapshotTTL)) && !o.sessions[snap.session].IsZero() {
			continue
		}
		o.bytes -= snap.bytes
		delete(o.snapshots, key)
		for _, handle := range snap.next {
			delete(o.cursors, handle)
		}
		if !now.Before(snap.at.Add(2 * observerSnapshotTTL)) {
			continue
		}
		if len(o.expiredSnapshots) >= observerMaxSnapshots {
			var oldestKey string
			var oldest *observerSnapshot
			for candidate, retained := range o.expiredSnapshots {
				if oldest == nil || retained.at.Before(oldest.at) {
					oldestKey, oldest = candidate, retained
				}
			}
			o.dropExpired(oldestKey, oldest)
		}
		// Retain ownership, the effective query and list membership. Page
		// responses already prepared reference immutable projections.
		retained := &observerSnapshot{
			session: snap.session, scope: snap.scope, selection: snap.selection,
			at: snap.at, taskIDs: snap.taskIDs, next: snap.next,
		}
		o.expiredSnapshots[key] = retained
		for _, handle := range retained.next {
			o.expiredCursors[handle] = retained
		}
	}
}

func (o *observerState) dropExpired(key string, snap *observerSnapshot) {
	delete(o.expiredSnapshots, key)
	for _, handle := range snap.next {
		delete(o.expiredCursors, handle)
	}
}

func (o *observerState) reserve(session string, firstPage bool) bool {
	if o.pendingTotal >= observerMaxSnapshots || o.pending[session] >= observerSessionSnapshots {
		return false
	}
	if firstPage {
		if len(o.snapshots)+o.pendingTotal >= observerMaxSnapshots || o.bytes >= observerMaxBytes {
			return false
		}
		count := o.pending[session]
		for _, snap := range o.snapshots {
			if snap.session == session {
				count++
			}
		}
		if count >= observerSessionSnapshots {
			return false
		}
	}
	o.pending[session]++
	o.pendingTotal++
	return true
}

func (o *observerState) release(session string) {
	o.pendingTotal--
	o.pending[session]--
	if o.pending[session] == 0 {
		delete(o.pending, session)
	}
}

func (o *observerState) canIssueCursor(session string) bool {
	if len(o.cursors) >= observerMaxCursors {
		return false
	}
	count := 0
	for _, snap := range o.snapshots {
		if snap.session == session {
			count += len(snap.next)
		}
	}
	return count < observerSessionCursors
}

func (o *observerState) tag(kind string, nonce []byte) []byte {
	mac := hmac.New(sha256.New, o.tagKey[:])
	mac.Write([]byte("connie:observer:v1\x00" + o.config.Origin + "\x00" + o.config.Scope + "\x00" + kind + "\x00"))
	mac.Write(nonce)
	return mac.Sum(nil)[:16]
}

func (o *observerState) handle(kind string) string {
	var nonce [16]byte
	rand.Read(nonce[:])
	return hex.EncodeToString(nonce[:]) + hex.EncodeToString(o.tag(kind, nonce[:]))
}

func (o *observerState) validHandle(kind, value string) bool {
	if !wirejson.Hash(value) {
		return false
	}
	raw, _ := hex.DecodeString(value)
	return hmac.Equal(raw[16:], o.tag(kind, raw[:16]))
}

func (s *Server) serveObserver(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if err := s.observerRequest(w, r); err != nil {
		httpx.SendError(w, err)
	}
}

func (s *Server) observerRequest(w http.ResponseWriter, r *http.Request) error {
	path := r.URL.EscapedPath()
	if len(path) > 160 || len(r.URL.RawQuery) > 1024 || r.URL.ForceQuery {
		return model.Invalid
	}
	if path == "/observe/v1/session" {
		if r.Method != http.MethodPost {
			return model.WrongMethod
		}
		return s.observerLogin(w, r)
	}
	out, err := s.observerReadRequest(r)
	if err == nil {
		httpx.WriteJSON(w, http.StatusOK, out)
	}
	return err
}

func (s *Server) observerReadRequest(r *http.Request) (*observerEnvelope, error) {
	o := &s.observer
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.config.Scope == "" {
		return nil, observerDisabled
	}
	if r.TLS == nil || !o.acceptOrigin(r, false) {
		return nil, observerForbidden
	}
	now := s.now().UTC()
	o.clean(now)
	cookies := r.CookiesNamed(observerCookie)
	if len(cookies) != 1 || !wirejson.Hash(cookies[0].Value) || o.sessions[cookies[0].Value].IsZero() {
		return nil, observerUnauthorized
	}
	if r.Method != http.MethodGet {
		return nil, observerForbidden
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return nil, model.Invalid
	}
	return s.observerQuery(r, cookies[0].Value, now)
}

func (o *observerState) acceptOrigin(r *http.Request, required bool) bool {
	values := r.Header.Values("Origin")
	if len(values) == 0 {
		return !required
	}
	return len(values) == 1 && values[0] == o.config.Origin
}

func (s *Server) observerLogin(w http.ResponseWriter, r *http.Request) error {
	o := &s.observer
	o.mu.Lock()
	if o.config.Scope == "" {
		o.mu.Unlock()
		return observerDisabled
	}
	if r.TLS == nil || !o.acceptOrigin(r, true) {
		o.mu.Unlock()
		return observerForbidden
	}
	generation := o.generation
	o.mu.Unlock()

	if r.URL.RawQuery != "" {
		return model.Invalid
	}
	if !httpx.ContentType(r, "application/json") || !httpx.IdentityEncoding(r) {
		return model.UnsupportedMedia
	}
	if r.ContentLength > observerMaxLoginBody {
		return model.TooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, observerMaxLoginBody+1))
	if err != nil {
		return model.Invalid
	}
	if len(raw) > observerMaxLoginBody {
		return model.TooLarge
	}
	v, err := wirejson.Decode(raw)
	body, ok := v.(Object)
	credential := wirejson.Str(body, "credential")
	if err != nil || !ok || len(body) != 1 || len(credential) == 0 || len(credential) > 512 {
		return model.Invalid
	}

	cookie, retry, err := s.observerAuthenticate(r.CookiesNamed(observerCookie), generation, credential)
	if retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
	}
	if err != nil {
		return err
	}
	http.SetCookie(w, cookie)
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
	return nil
}

func (s *Server) observerAuthenticate(cookies []*http.Cookie, generation uint64, credential string) (*http.Cookie, int, error) {
	o := &s.observer
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.generation != generation {
		return nil, 0, observerUnauthorized
	}
	now := s.now().UTC()
	if !now.Before(o.resetAt) {
		o.failures = 0
		o.resetAt = now.Add(time.Minute)
	}
	if o.failures >= 8 {
		return nil, int(o.resetAt.Sub(now)/time.Second) + 1, observerThrottled
	}
	if !observerDigestMatches(o.config.CredentialDigest, credential) {
		o.failures++
		return nil, 0, observerUnauthorized
	}
	if len(cookies) == 1 {
		delete(o.sessions, cookies[0].Value)
	}
	o.clean(now)
	if len(o.sessions) >= observerMaxSessions {
		return nil, 0, model.Unavailable
	}
	var random [32]byte
	rand.Read(random[:])
	token := hex.EncodeToString(random[:])
	expires := now.Add(observerSessionTTL)
	o.sessions[token] = expires
	return &http.Cookie{Name: observerCookie, Value: token, Path: "/", Secure: true,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: expires, MaxAge: int(observerSessionTTL / time.Second)}, 0, nil
}
