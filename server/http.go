package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

type connectionKey struct{}

type hopMessage struct {
	bearer, id string
}

type connectionMessages struct {
	mu   sync.Mutex
	seen map[hopMessage][sha256.Size]byte
}

// ConnContext scopes transport message IDs to a single authenticated HTTP hop.
// Durable business replay works independently of connection lifetime.
func (s *Server) ConnContext(ctx context.Context, _ net.Conn) context.Context {
	return context.WithValue(ctx, connectionKey{}, &connectionMessages{
		seen: make(map[hopMessage][sha256.Size]byte),
	})
}

func receiveMessage(w http.ResponseWriter, r *http.Request, e Envelope, commit func() error) error {
	hop, ok := r.Context().Value(connectionKey{}).(*connectionMessages)
	if !ok {
		return commit()
	}
	key := hopMessage{token(r), e.MessageID}
	sum := sha256.Sum256(jsonBytes(e))
	hop.mu.Lock()
	defer hop.mu.Unlock()
	if original, seen := hop.seen[key]; seen && original != sum {
		return conflict
	}
	if err := commit(); err != nil {
		return err
	}
	hop.seen[key] = sum
	if r.ProtoMajor == 1 && len(hop.seen) >= 4096 {
		w.Header().Set("Connection", "close")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(jsonBytes(v))
}

func sendError(w http.ResponseWriter, err error) {
	var e *responseError
	if !errors.As(err, &e) {
		e = unavailable
	}
	writeJSON(w, e.Status, e)
}

func token(r *http.Request) string {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	scheme, value, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !bearer(value) {
		return ""
	}
	return value
}
func contentType(r *http.Request, expected string) bool {
	values := r.Header.Values("Content-Type")
	if len(values) != 1 {
		return false
	}
	kind, params, err := mime.ParseMediaType(values[0])
	if err != nil || kind != expected {
		return false
	}
	if len(params) == 0 {
		return true
	}
	return expected == "application/json" && len(params) == 1 && strings.EqualFold(params["charset"], "utf-8")
}
func identity(r *http.Request) bool {
	values := r.Header.Values("Content-Encoding")
	return len(values) == 0 || (len(values) == 1 && strings.EqualFold(values[0], "identity"))
}
func requestEnvelope(r *http.Request, kinds ...string) (Envelope, error) {
	if !contentType(r, "application/json") || !identity(r) {
		return Envelope{}, unsupportedMedia
	}
	if r.ContentLength > maxEnvelope {
		return Envelope{}, tooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxEnvelope+1))
	if err != nil {
		return Envelope{}, invalid
	}
	if len(raw) > maxEnvelope {
		return Envelope{}, tooLarge
	}
	e, err := decodeEnvelope(raw)
	if err != nil {
		return Envelope{}, err
	}
	for _, k := range kinds {
		if k == e.Type {
			return e, nil
		}
	}
	return Envelope{}, invalid
}

func escapedSegments(path string) ([]string, error) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, p := range parts {
		if p == "." || p == ".." {
			return nil, invalid
		}
		v, err := url.PathUnescape(p)
		if err != nil || !id(v) {
			return nil, invalid
		}
		parts[i] = v
	}
	return parts, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	path := r.URL.EscapedPath()
	if path == "/observe/v1" || strings.HasPrefix(path, "/observe/v1/") {
		s.serveObserver(w, r)
		return
	}
	if path == "/v1/collab" || strings.HasPrefix(path, "/v1/collab/") {
		if err := s.serveCollab(w, r); err != nil {
			sendError(w, err)
		}
		return
	}
	if (strings.HasPrefix(path, "/fixture/") || strings.HasPrefix(path, "/v1/")) && len(r.CookiesNamed(observerCookie)) != 0 {
		sendError(w, observerForbidden)
		return
	}
	trace := requestLog{operation: "http"}
	r = r.WithContext(context.WithValue(r.Context(), requestLogKey{}, &trace))
	if err := s.serve(w, r, &trace); err != nil {
		level, reason, status := logFailure(err)
		fields := []any{"reason", reason, "http_status", status}
		if trace.state != "" {
			fields = append(fields, "execution_state", trace.state)
		}
		s.log(level, trace.operation+".rejected", trace.link, fields...)
		sendError(w, err)
	}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, trace *requestLog) error {
	path := r.URL.EscapedPath()
	if path == "/healthz" {
		trace.operation = "health"
		if r.Method != "GET" {
			return wrongMethod
		}
		if err := s.db.PingContext(r.Context()); err != nil {
			return classifiedFailure{err, "sqlite_ping"}
		}
		probe, err := os.CreateTemp(s.dir, ".probe-")
		if err != nil {
			return err
		}
		if err := errors.Join(probe.Close(), os.Remove(probe.Name())); err != nil {
			return err
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return nil
	}
	if path == "/fixture/feishu" || strings.HasPrefix(path, "/fixture/tasks/") {
		trace.operation = "fixture"
		if !s.config.mock {
			return notFound
		}
		if subtle.ConstantTimeCompare([]byte(token(r)), []byte(s.config.fixture)) != 1 {
			return unauthorized
		}
		return s.fixture(w, r, trace)
	}
	switch {
	case path == "/v1/poll", path == "/v1/events", path == "/v1/artifacts/manifest", strings.HasPrefix(path, "/v1/artifacts/"):
		switch path {
		case "/v1/poll":
			trace.operation = "poll"
		case "/v1/events":
			trace.operation = "event"
		case "/v1/artifacts/manifest":
			trace.operation = "artifact_manifest"
		default:
			trace.operation = "artifact_download"
			if r.Method == http.MethodPut {
				trace.operation = "artifact_upload"
			}
		}
		executor := s.config.executors[token(r)]
		if executor == "" {
			return unauthorized
		}
		trace.link.executor = executor
		return s.executor(w, r, executor, trace)
	default:
		return notFound
	}
}

func (s *Server) fixture(w http.ResponseWriter, r *http.Request, trace *requestLog) error {
	var view taskView
	if r.URL.EscapedPath() == "/fixture/feishu" {
		if r.Method != "POST" {
			return wrongMethod
		}
		e, err := requestEnvelope(r, "dispatch", "confirmation", "cancel_request")
		if err != nil {
			return err
		}
		trace.operation = e.Type
		trace.link.envelope(e)
		var didExpire bool
		err = receiveMessage(w, r, e, func() error {
			var rejection error
			err := s.transact(r.Context(), func(tx *sql.Tx) error {
				var err error
				view, err = s.ingress(tx, e, &didExpire, &trace.link)
				if errors.Is(err, expired) {
					rejection = err
					return nil // persist the expired gate before responding 410
				}
				return err
			})
			if err != nil {
				return err
			}
			if didExpire {
				s.log(slog.LevelInfo, "confirmation.expired", trace.link)
			}
			return rejection
		})
		if err != nil {
			return err
		}
		if e.Type == "confirmation" {
			s.log(slog.LevelInfo, "confirmation."+str(e.Payload, "decision"), trace.link)
		} else {
			s.log(slog.LevelInfo, e.Type+".accepted", trace.link)
			if e.Type == "dispatch" && view.Confirmation.State == "pending" {
				s.log(slog.LevelInfo, "confirmation.pending", trace.link)
			}
		}
	} else {
		trace.operation = "task_view"
		if r.Method != "GET" {
			return wrongMethod
		}
		segments, err := escapedSegments(r.URL.EscapedPath())
		if err != nil || len(segments) != 3 {
			return invalid
		}
		trace.link.task = segments[2]
		var didExpire bool
		if err := s.transact(r.Context(), func(tx *sql.Tx) error {
			t, err := loadMockTask(tx, segments[2])
			if err != nil {
				return err
			}
			trace.link.message = t.View.Dispatch.MessageID
			trace.link.fillTask(t)
			didExpire = t.expire(s.now().UnixMilli())
			if didExpire {
				if err := saveMockTask(tx, t); err != nil {
					return err
				}
			}
			view = t.View
			return nil
		}); err != nil {
			return err
		}
		if didExpire {
			s.log(slog.LevelInfo, "confirmation.expired", trace.link)
		}
		s.log(slog.LevelInfo, "task_view.accepted", trace.link)
	}
	writeJSON(w, 200, view)
	return nil
}

func (s *Server) executor(w http.ResponseWriter, r *http.Request, executor string, trace *requestLog) error {
	switch r.URL.EscapedPath() {
	case "/v1/poll":
		if r.Method != "GET" {
			return wrongMethod
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 2 || len(q["executor_id"]) != 1 || len(q["agent_id"]) != 1 ||
			!id(q.Get("executor_id")) || !id(q.Get("agent_id")) {
			return invalid
		}
		agent := q.Get("agent_id")
		trace.link.agent = agent
		if q.Get("executor_id") != executor || !s.config.registered(executor, agent) {
			return forbidden
		}
		if !s.config.mock {
			s.log(slog.LevelInfo, "poll.accepted", trace.link, "message_count", 0)
			writeJSON(w, 200, map[string]any{"messages": []Envelope{}})
			return nil
		}
		var messages []Envelope
		if err := s.transact(r.Context(), func(tx *sql.Tx) error {
			var err error
			messages, err = s.poll(tx, executor, agent)
			return err
		}); err != nil {
			return err
		}
		s.log(slog.LevelInfo, "poll.accepted", trace.link, "message_count", len(messages))
		for _, e := range messages {
			link := trace.link
			link.envelope(e)
			s.log(slog.LevelInfo, "poll.message", link, "message_type", e.Type)
		}
		writeJSON(w, 200, map[string]any{"messages": messages})
		return nil
	case "/v1/events", "/v1/artifacts/manifest":
		if r.Method != "POST" {
			return wrongMethod
		}
		manifest := r.URL.EscapedPath() == "/v1/artifacts/manifest"
		kinds := []string{"status", "result", "sync"}
		if manifest {
			kinds = []string{"artifact_manifest"}
		}
		e, err := requestEnvelope(r, kinds...)
		if err != nil {
			return err
		}
		trace.operation = e.Type
		trace.state = str(e.Payload, "execution_state")
		trace.link.envelope(e)
		var seq int64
		var reply string
		var replayResult bool
		if err := receiveMessage(w, r, e, func() error {
			return s.transact(r.Context(), func(tx *sql.Tx) error {
				t, err := s.ownedTask(tx, str(e.Payload, "task_id"), executor)
				if err != nil {
					return err
				}
				trace.link.fillTask(t)
				if manifest {
					return s.manifest(tx, t, e)
				}
				replayResult = e.Type == "result" && t.View.Result != nil
				if err := s.event(tx, t, e); err != nil {
					return err
				}
				seq = t.View.LastEventSeq
				reply = t.View.Reply.State
				return nil
			})
		}); err != nil {
			return err
		}
		if manifest {
			s.log(slog.LevelInfo, "artifact_manifest.accepted", trace.link)
			w.WriteHeader(204)
		} else {
			state, evidence := str(e.Payload, "execution_state"), str(e.Payload, "evidence")
			fields := []any{"execution_state", state, "last_event_seq", seq}
			if evidence != "" {
				fields = append(fields, "evidence", evidence)
			}
			s.log(slog.LevelInfo, e.Type+".accepted", trace.link, fields...)
			if e.Type == "result" {
				switch {
				case replayResult:
					s.log(slog.LevelInfo, "reply.replay_suppressed", trace.link)
				case reply == "unknown":
					s.log(slog.LevelWarn, "reply.unknown", trace.link, "reason", "outcome_unknown")
				case reply == "sent":
					s.log(slog.LevelInfo, "reply.sent", trace.link)
				}
			}
			writeJSON(w, 200, map[string]int64{"last_event_seq": seq})
		}
		return nil
	default:
		segments, err := escapedSegments(r.URL.EscapedPath())
		if err != nil || len(segments) != 4 {
			return invalid
		}
		return s.artifactBytes(w, r, executor, segments[2], segments[3], trace)
	}
}

func (s *Server) artifactBytes(w http.ResponseWriter, r *http.Request, executor, taskID, artifactID string, trace *requestLog) error {
	if r.Method != "GET" && r.Method != "PUT" {
		return wrongMethod
	}
	trace.link.task = taskID
	var a *artifact
	get := func(tx *sql.Tx) error {
		t, err := s.ownedTask(tx, taskID, executor)
		if err != nil {
			return err
		}
		trace.link.fillTask(t)
		if r.Method == "PUT" && !t.Eligible {
			return notReady
		}
		a, err = loadArtifact(tx, taskID, artifactID)
		return err
	}
	if err := s.transact(r.Context(), get); err != nil {
		return err
	}
	if r.Method == "GET" {
		if a == nil || a.Key == "" {
			return notFound
		}
		f, err := s.openVerified(a)
		if errors.Is(err, notReady) {
			return notFound
		}
		if err != nil {
			return err
		}
		defer f.Close()
		w.Header().Set("Content-Type", a.Media)
		w.Header().Set("Content-Length", strconv.FormatInt(a.Size, 10))
		w.WriteHeader(200)
		if _, err := io.CopyN(w, f, a.Size); err != nil {
			s.log(slog.LevelError, "artifact_download.failed", trace.link, "reason", "stream")
		} else {
			s.log(slog.LevelInfo, "artifact_download.accepted", trace.link)
		}
		return nil
	}
	if !contentType(r, "application/octet-stream") || !identity(r) {
		return unsupportedMedia
	}
	if r.ContentLength > maxArtifact {
		return classifiedFailure{tooLarge, "artifact_size_limit"}
	}
	if a == nil {
		return notReady
	}
	key, err := s.stage(r.Body, *a)
	if err != nil {
		return err
	}
	referenced := false
	// Once SQLite has accepted the update, an ambiguous commit must leave
	// the verified file available to whichever DB state survives.
	defer func() {
		if !referenced {
			os.Remove(filepath.Join(s.dir, key))
		}
	}()
	err = s.transact(r.Context(), func(tx *sql.Tx) error {
		if err := get(tx); err != nil {
			return err
		}
		if a == nil {
			return notReady
		}
		var err error
		referenced, err = s.publish(tx, taskID, artifactID, a, key)
		return err
	})
	if err != nil {
		return err
	}
	s.log(slog.LevelInfo, "artifact_upload.accepted", trace.link, "published", referenced)
	w.WriteHeader(204)
	return nil
}
