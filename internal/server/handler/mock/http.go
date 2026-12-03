package mock

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/httpx"
	"connie/internal/server/model"
	mockservice "connie/internal/server/service/mock"
)

type Service interface {
	Registered(executor, agent string) bool
	Ingress(tx *sql.Tx, envelope model.Envelope, didExpire *bool, fillLink func(task *mockservice.Task)) (mockservice.TaskView, error)
	ViewTask(tx *sql.Tx, id string, fillLink func(task *mockservice.Task)) (mockservice.TaskView, bool, error)
	Poll(tx *sql.Tx, executor, agent string) ([]model.Envelope, error)
	OwnedTask(tx *sql.Tx, id, executor string) (*mockservice.Task, error)
	Manifest(tx *sql.Tx, task *mockservice.Task, envelope model.Envelope) error
	Event(tx *sql.Tx, task *mockservice.Task, envelope model.Envelope) error
	Artifact(tx *sql.Tx, taskID, artifactID, executor string, forUpload bool, fillLink func(task *mockservice.Task)) (*model.Artifact, error)
	OpenArtifact(artifact *model.Artifact) (*os.File, error)
	StageArtifact(reader io.Reader, artifact model.Artifact) (string, error)
	PublishArtifact(tx *sql.Tx, taskID, artifactID string, artifact *model.Artifact, key string) (bool, error)
	DiscardArtifact(key string)
}

type Handler struct {
	Service   Service
	Fixture   string
	Executors map[string]string
	Logger    *slog.Logger
	Transact  func(ctx context.Context, fn func(tx *sql.Tx) error) error
}

func Match(path string) bool {
	return path == "/fixture/feishu" || strings.HasPrefix(path, "/fixture/tasks/") ||
		path == "/v1/poll" || path == "/v1/events" || strings.HasPrefix(path, "/v1/artifacts/")
}

func fillTask(link *httpx.Link, task *mockservice.Task) {
	link.FillTask(task.Target(), task.Thread, task.Turn, task.View.LastEventSeq)
}

func (s Handler) Serve(w http.ResponseWriter, r *http.Request, trace *httpx.Trace) error {
	path := r.URL.EscapedPath()
	if path == "/fixture/feishu" || strings.HasPrefix(path, "/fixture/tasks/") {
		trace.Operation = "fixture"
		if subtle.ConstantTimeCompare([]byte(httpx.BearerToken(r)), []byte(s.Fixture)) != 1 {
			return model.Unauthorized
		}
		return s.fixture(w, r, trace)
	}
	switch {
	case path == "/v1/poll", path == "/v1/events", path == "/v1/artifacts/manifest", strings.HasPrefix(path, "/v1/artifacts/"):
		switch path {
		case "/v1/poll":
			trace.Operation = "poll"
		case "/v1/events":
			trace.Operation = "event"
		case "/v1/artifacts/manifest":
			trace.Operation = "artifact_manifest"
		default:
			trace.Operation = "artifact_download"
			if r.Method == http.MethodPut {
				trace.Operation = "artifact_upload"
			}
		}
		executor := s.Executors[httpx.BearerToken(r)]
		if executor == "" {
			return model.Unauthorized
		}
		trace.Link.Executor = executor
		return s.executor(w, r, executor, trace)
	default:
		return model.NotFound
	}
}

func (s *Handler) fixture(w http.ResponseWriter, r *http.Request, trace *httpx.Trace) error {
	var view mockservice.TaskView
	if r.URL.EscapedPath() == "/fixture/feishu" {
		if r.Method != "POST" {
			return model.WrongMethod
		}
		e, err := RequestEnvelope(r, "dispatch", "confirmation", "cancel_request")
		if err != nil {
			return err
		}
		trace.Operation = e.Type
		trace.Link.Envelope(e)
		var didExpire bool
		err = ReceiveMessage(w, r, e, func() error {
			var rejection error
			err := s.Transact(r.Context(), func(tx *sql.Tx) error {
				var err error
				view, err = s.Service.Ingress(tx, e, &didExpire, func(t *mockservice.Task) { fillTask(&trace.Link, t) })
				if errors.Is(err, model.Expired) {
					rejection = err
					return nil // persist the expired gate before responding 410
				}
				return err
			})
			if err != nil {
				return err
			}
			if didExpire {
				httpx.Log(s.Logger, slog.LevelInfo, "confirmation.expired", trace.Link)
			}
			return rejection
		})
		if err != nil {
			return err
		}
		if e.Type == "confirmation" {
			httpx.Log(s.Logger, slog.LevelInfo, "confirmation."+wirejson.Str(e.Payload, "decision"), trace.Link)
		} else {
			httpx.Log(s.Logger, slog.LevelInfo, e.Type+".accepted", trace.Link)
			if e.Type == "dispatch" && view.Confirmation.State == "pending" {
				httpx.Log(s.Logger, slog.LevelInfo, "confirmation.pending", trace.Link)
			}
		}
	} else {
		trace.Operation = "task_view"
		if r.Method != "GET" {
			return model.WrongMethod
		}
		segments, err := httpx.EscapedSegments(r.URL.EscapedPath())
		if err != nil || len(segments) != 3 {
			return model.Invalid
		}
		trace.Link.Task = segments[2]
		var didExpire bool
		if err := s.Transact(r.Context(), func(tx *sql.Tx) error {
			var err error
			view, didExpire, err = s.Service.ViewTask(tx, segments[2], func(t *mockservice.Task) {
				trace.Link.Message = t.View.Dispatch.MessageID
				fillTask(&trace.Link, t)
			})
			return err
		}); err != nil {
			return err
		}
		if didExpire {
			httpx.Log(s.Logger, slog.LevelInfo, "confirmation.expired", trace.Link)
		}
		httpx.Log(s.Logger, slog.LevelInfo, "task_view.accepted", trace.Link)
	}
	httpx.WriteJSON(w, 200, view)
	return nil
}

func (s *Handler) executor(w http.ResponseWriter, r *http.Request, executor string, trace *httpx.Trace) error {
	switch r.URL.EscapedPath() {
	case "/v1/poll":
		if r.Method != "GET" {
			return model.WrongMethod
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 2 || len(q["executor_id"]) != 1 || len(q["agent_id"]) != 1 ||
			!wirejson.ID(q.Get("executor_id")) || !wirejson.ID(q.Get("agent_id")) {
			return model.Invalid
		}
		agent := q.Get("agent_id")
		trace.Link.Agent = agent
		if q.Get("executor_id") != executor || !s.Service.Registered(executor, agent) {
			return model.Forbidden
		}
		var messages []model.Envelope
		if err := s.Transact(r.Context(), func(tx *sql.Tx) error {
			var err error
			messages, err = s.Service.Poll(tx, executor, agent)
			return err
		}); err != nil {
			return err
		}
		httpx.Log(s.Logger, slog.LevelInfo, "poll.accepted", trace.Link, "message_count", len(messages))
		for _, e := range messages {
			link := trace.Link
			link.Envelope(e)
			httpx.Log(s.Logger, slog.LevelInfo, "poll.message", link, "message_type", e.Type)
		}
		httpx.WriteJSON(w, 200, map[string]any{"messages": messages})
		return nil
	case "/v1/events", "/v1/artifacts/manifest":
		if r.Method != "POST" {
			return model.WrongMethod
		}
		manifest := r.URL.EscapedPath() == "/v1/artifacts/manifest"
		kinds := []string{"status", "result", "sync"}
		if manifest {
			kinds = []string{"artifact_manifest"}
		}
		e, err := RequestEnvelope(r, kinds...)
		if err != nil {
			return err
		}
		trace.Operation = e.Type
		trace.State = wirejson.Str(e.Payload, "execution_state")
		trace.Link.Envelope(e)
		var seq int64
		var reply string
		var replayResult bool
		if err := ReceiveMessage(w, r, e, func() error {
			return s.Transact(r.Context(), func(tx *sql.Tx) error {
				t, err := s.Service.OwnedTask(tx, wirejson.Str(e.Payload, "task_id"), executor)
				if err != nil {
					return err
				}
				fillTask(&trace.Link, t)
				if manifest {
					return s.Service.Manifest(tx, t, e)
				}
				replayResult = e.Type == "result" && t.View.Result != nil
				if err := s.Service.Event(tx, t, e); err != nil {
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
			httpx.Log(s.Logger, slog.LevelInfo, "artifact_manifest.accepted", trace.Link)
			w.WriteHeader(204)
		} else {
			state, evidence := wirejson.Str(e.Payload, "execution_state"), wirejson.Str(e.Payload, "evidence")
			fields := []any{"execution_state", state, "last_event_seq", seq}
			if evidence != "" {
				fields = append(fields, "evidence", evidence)
			}
			httpx.Log(s.Logger, slog.LevelInfo, e.Type+".accepted", trace.Link, fields...)
			if e.Type == "result" {
				switch {
				case replayResult:
					httpx.Log(s.Logger, slog.LevelInfo, "reply.replay_suppressed", trace.Link)
				case reply == "unknown":
					httpx.Log(s.Logger, slog.LevelWarn, "reply.unknown", trace.Link, "reason", "outcome_unknown")
				case reply == "sent":
					httpx.Log(s.Logger, slog.LevelInfo, "reply.sent", trace.Link)
				}
			}
			httpx.WriteJSON(w, 200, map[string]int64{"last_event_seq": seq})
		}
		return nil
	default:
		segments, err := httpx.EscapedSegments(r.URL.EscapedPath())
		if err != nil || len(segments) != 4 {
			return model.Invalid
		}
		return s.artifactBytes(w, r, executor, segments[2], segments[3], trace)
	}
}

func (s *Handler) artifactBytes(w http.ResponseWriter, r *http.Request, executor, taskID, artifactID string, trace *httpx.Trace) error {
	if r.Method != "GET" && r.Method != "PUT" {
		return model.WrongMethod
	}
	trace.Link.Task = taskID
	var a *model.Artifact
	get := func(tx *sql.Tx) error {
		var err error
		a, err = s.Service.Artifact(tx, taskID, artifactID, executor, r.Method == "PUT", func(t *mockservice.Task) { fillTask(&trace.Link, t) })
		return err
	}
	if err := s.Transact(r.Context(), get); err != nil {
		return err
	}
	if r.Method == "GET" {
		if a == nil || a.Key == "" {
			return model.NotFound
		}
		f, err := s.Service.OpenArtifact(a)
		if errors.Is(err, model.NotReady) {
			return model.NotFound
		}
		if err != nil {
			return err
		}
		defer f.Close()
		w.Header().Set("Content-Type", a.Media)
		w.Header().Set("Content-Length", strconv.FormatInt(a.Size, 10))
		w.WriteHeader(200)
		if _, err := io.CopyN(w, f, a.Size); err != nil {
			httpx.Log(s.Logger, slog.LevelError, "artifact_download.failed", trace.Link, "reason", "stream")
		} else {
			httpx.Log(s.Logger, slog.LevelInfo, "artifact_download.accepted", trace.Link)
		}
		return nil
	}
	if !httpx.ContentType(r, "application/octet-stream") || !httpx.IdentityEncoding(r) {
		return model.UnsupportedMedia
	}
	if r.ContentLength > model.MaxArtifact {
		return model.ClassifiedFailure{Err: model.TooLarge, Reason: "artifact_size_limit"}
	}
	if a == nil {
		return model.NotReady
	}
	key, err := s.Service.StageArtifact(r.Body, *a)
	if err != nil {
		return err
	}
	referenced := false
	// Once SQLite has accepted the update, an ambiguous commit must leave
	// the verified file available to whichever DB state survives.
	defer func() {
		if !referenced {
			s.Service.DiscardArtifact(key)
		}
	}()
	err = s.Transact(r.Context(), func(tx *sql.Tx) error {
		if err := get(tx); err != nil {
			return err
		}
		if a == nil {
			return model.NotReady
		}
		var err error
		referenced, err = s.Service.PublishArtifact(tx, taskID, artifactID, a, key)
		return err
	})
	if err != nil {
		return err
	}
	httpx.Log(s.Logger, slog.LevelInfo, "artifact_upload.accepted", trace.Link, "published", referenced)
	w.WriteHeader(204)
	return nil
}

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
func ConnContext(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, connectionKey{}, &connectionMessages{
		seen: make(map[hopMessage][sha256.Size]byte),
	})
}

func ReceiveMessage(w http.ResponseWriter, r *http.Request, e model.Envelope, commit func() error) error {
	hop, ok := r.Context().Value(connectionKey{}).(*connectionMessages)
	if !ok {
		return commit()
	}
	key := hopMessage{httpx.BearerToken(r), e.MessageID}
	sum := sha256.Sum256(wirejson.JSONBytes(e))
	hop.mu.Lock()
	defer hop.mu.Unlock()
	if original, seen := hop.seen[key]; seen && original != sum {
		return model.Conflict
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

func RequestEnvelope(r *http.Request, kinds ...string) (model.Envelope, error) {
	if !httpx.ContentType(r, "application/json") || !httpx.IdentityEncoding(r) {
		return model.Envelope{}, model.UnsupportedMedia
	}
	if r.ContentLength > model.MaxEnvelope {
		return model.Envelope{}, model.TooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, model.MaxEnvelope+1))
	if err != nil {
		return model.Envelope{}, model.Invalid
	}
	if len(raw) > model.MaxEnvelope {
		return model.Envelope{}, model.TooLarge
	}
	e, err := model.DecodeEnvelope(raw)
	if err != nil {
		return model.Envelope{}, err
	}
	for _, k := range kinds {
		if k == e.Type {
			return e, nil
		}
	}
	return model.Envelope{}, model.Invalid
}
