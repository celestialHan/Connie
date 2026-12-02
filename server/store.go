package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"connie/server/pkg/log"
)

// Router receives only verified dispatches. Its output must preserve the envelope.
type Router interface {
	Route(Envelope, Source) (Envelope, error)
}

type MockRouter struct{}

func (MockRouter) Route(e Envelope, s Source) (Envelope, error) {
	if e.Type != "dispatch" || !s.matches(e.Payload) {
		return Envelope{}, forbidden
	}
	return e, nil
}

// Sender determines an in-transaction mock outcome. Implementations must be
// side-effect-free: the transaction can fail after this method returns.
type Sender interface {
	Outcome(source Source, result Envelope) string
}

type MockSender struct{}

func (MockSender) Outcome(source Source, _ Envelope) string { return source.ReplyOutcome }

type Options struct {
	Logger              *slog.Logger
	Router              Router
	Sender              Sender
	Now                 func() time.Time
	FeishuApps          map[string]FeishuApp
	FeishuConfirmations FeishuConfirmationResolver
	Observer            *ObserverConfig
	WorkbenchSessions   func(context.Context, string, string) (Object, string)
}
type Server struct {
	serverEpoch         string
	observer            observerState
	collabHub           collabHub
	logger              *slog.Logger
	db                  *sql.DB
	dir                 string
	config              Config
	router              Router
	sender              Sender
	now                 func() time.Time
	feishuApps          map[string]FeishuApp
	feishuConfirmations FeishuConfirmationResolver
	workbenchSessions   func(context.Context, string, string) (Object, string)
}

func Open(cfg Config, dbPath, artifacts string, opts Options) (_ *Server, openErr error) {
	logger := opts.Logger
	if logger == nil {
		logger = log.NewJSONLogger(nil)
	}
	log.Emit(logger, slog.LevelInfo, "server", "server.starting")
	stage := "config"
	defer func() {
		if openErr != nil {
			log.Emit(logger, slog.LevelError, "server", "server.start_failed", "reason", stage)
		}
	}()
	if cfg.agents == nil || dbPath == "" || artifacts == "" {
		return nil, fmt.Errorf("server config and paths required")
	}
	apps, err := copyFeishuApps(opts.FeishuApps)
	if err != nil {
		return nil, err
	}
	stage = "storage_paths"
	path, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(artifacts, 0700); err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(artifacts)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: path}
	dsn.RawQuery = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_txlock=immediate"
	stage = "sqlite_open"
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Server{serverEpoch: randomCollabID(), logger: logger, db: db, dir: dir, config: cfg, now: opts.Now, feishuApps: apps,
		feishuConfirmations: opts.FeishuConfirmations, workbenchSessions: opts.WorkbenchSessions}
	if err := s.SetObserverConfig(opts.Observer); err != nil {
		db.Close()
		return nil, err
	}
	if s.now == nil {
		s.now = time.Now
	}
	if cfg.mock {
		s.router, s.sender = opts.Router, opts.Sender
		if s.router == nil {
			s.router = MockRouter{}
		}
		if s.sender == nil {
			s.sender = MockSender{}
		}
	}
	stage = "sqlite_initialize"
	var existing bool
	if err := s.initialize(&existing); err != nil {
		db.Close()
		return nil, err
	}
	log.Emit(logger, slog.LevelInfo, "server", "sqlite.ready", "existing", existing)
	if existing {
		log.Emit(logger, slog.LevelInfo, "server", "server.restarted")
	}
	log.Emit(logger, slog.LevelInfo, "server", "server.ready")
	return s, nil
}
func (s *Server) Close() error {
	s.CloseDaemonConnections()
	err := s.db.Close()
	if err != nil {
		s.log(slog.LevelError, "sqlite.close_failed", logLink{}, "reason", "close")
	} else {
		s.log(slog.LevelInfo, "server.closed", logLink{})
	}
	return err
}

func (s *Server) initialize(existing *bool) error {
	probe, err := os.CreateTemp(s.dir, ".probe-")
	if err != nil {
		return err
	}
	closeErr := probe.Close()
	removeErr := os.Remove(probe.Name())
	if err := errors.Join(closeErr, removeErr); err != nil {
		return err
	}
	return s.transact(context.Background(), func(tx *sql.Tx) error {
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='task')").Scan(existing); err != nil {
			return err
		}
		_, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS feishu_nonce (
	app_id TEXT NOT NULL, nonce TEXT NOT NULL, expires_at INTEGER NOT NULL,
	PRIMARY KEY(app_id, nonce)
);
CREATE INDEX IF NOT EXISTS feishu_nonce_expiry ON feishu_nonce(expires_at);
CREATE TABLE IF NOT EXISTS agent (
	executor_id BLOB NOT NULL, id BLOB NOT NULL, PRIMARY KEY (executor_id,id)
);
CREATE TABLE IF NOT EXISTS task (
	id BLOB PRIMARY KEY NOT NULL, source_ref BLOB NOT NULL UNIQUE,
	executor_id BLOB NOT NULL, agent_id BLOB NOT NULL, state BLOB NOT NULL,
	FOREIGN KEY (executor_id,agent_id) REFERENCES agent(executor_id,id)
);
CREATE INDEX IF NOT EXISTS task_agent ON task(executor_id,agent_id,id);
CREATE TABLE IF NOT EXISTS artifact (
	task_id BLOB NOT NULL REFERENCES task(id), id BLOB NOT NULL, hash TEXT NOT NULL,
	size INTEGER NOT NULL, media TEXT NOT NULL, local_ref BLOB, storage_key TEXT,
	PRIMARY KEY(task_id,id)
);`)
		if err != nil {
			return err
		}
		if err := migrateObserverSource(tx); err != nil {
			return err
		}
		for executor, agents := range s.config.agents {
			for _, agent := range agents {
				if _, err := tx.Exec("INSERT INTO agent(executor_id,id) VALUES(?,?) ON CONFLICT DO NOTHING", []byte(executor), []byte(agent)); err != nil {
					return err
				}
			}
		}
		return initializeCollab(tx)
	})
}

func (s *Server) transact(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		s.log(slog.LevelError, "sqlite.transaction_failed", requestLink(ctx), "reason", "begin")
		return err
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			s.log(slog.LevelError, "sqlite.transaction_failed", requestLink(ctx), "reason", "rollback")
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		s.log(slog.LevelError, "sqlite.transaction_failed", requestLink(ctx), "reason", "commit")
		return err
	}
	return nil
}

type confirmationView struct {
	State       string  `json:"state"`
	ExpiresAt   *int64  `json:"expires_at"`
	BindingHash *string `json:"binding_hash"`
}
type replyView struct {
	State     string  `json:"state"`
	ReplyRef  string  `json:"reply_ref"`
	ResultRef *string `json:"result_ref"`
}
type taskView struct {
	Dispatch        Envelope         `json:"dispatch"`
	Confirmation    confirmationView `json:"confirmation"`
	CancelRequested bool             `json:"cancel_requested"`
	ExecutionState  *string          `json:"execution_state"`
	LastEventSeq    int64            `json:"last_event_seq"`
	Result          *Envelope        `json:"result"`
	Reply           replyView        `json:"reply"`
}
type task struct {
	View         taskView
	Source       Source
	Eligible     bool
	Cancel       *Envelope
	Thread, Turn string
	Evidence     string
	Events       []Envelope
	Dedup        map[string]map[string]Envelope
}

func (e *Envelope) UnmarshalJSON(raw []byte) error {
	d, err := decodeEnvelope(raw)
	if err == nil {
		*e = d
	}
	return err
}
func (t *task) state() string {
	if t.View.ExecutionState == nil {
		return ""
	}
	return *t.View.ExecutionState
}
func (t *task) target() Object { return obj(t.View.Dispatch.Payload, "target") }
func (t *task) expire(now int64) bool {
	gate := &t.View.Confirmation
	if gate.State != "pending" || now < *gate.ExpiresAt {
		return false
	}
	gate.State = "expired"
	return true
}
func (t *task) record(e Envelope) {
	byKey := t.Dedup[e.Type]
	if byKey == nil {
		byKey = map[string]Envelope{}
		t.Dedup[e.Type] = byKey
	}
	byKey[str(e.Payload, "idempotency_key")] = e
}
func (t *task) replay(e Envelope) (bool, error) {
	old, ok := t.Dedup[e.Type][str(e.Payload, "idempotency_key")]
	if ok && !same(old.Payload, e.Payload) {
		return false, conflict
	}
	return ok, nil
}

// Legacy unclassified rows remain mock-compatible, without changing their tag.
const mockTaskSource = "source_kind IN ('fixture','unknown')"

func loadMockTask(tx *sql.Tx, id string) (*task, error) {
	var raw []byte
	err := tx.QueryRow("SELECT state FROM task WHERE id=? AND "+mockTaskSource, []byte(id)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound
	}
	if err != nil {
		return nil, err
	}
	var t task
	if err := t.unmarshal(raw); err != nil {
		return nil, fmt.Errorf("read task: %w", err)
	}
	return &t, nil
}
func (t *task) unmarshal(raw []byte) error { return json.Unmarshal(raw, t) }
func saveMockTask(tx *sql.Tx, t *task) error {
	result, err := tx.Exec("UPDATE task SET state=? WHERE id=? AND "+mockTaskSource, jsonBytes(t), []byte(str(t.View.Dispatch.Payload, "task_id")))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return notFound
	}
	return err
}

func (s *Server) ownedTask(tx *sql.Tx, id, executor string) (*task, error) {
	if !s.config.mock {
		return nil, notFound
	}
	t, err := loadMockTask(tx, id)
	if err != nil {
		return nil, err
	}
	if executor != str(t.target(), "executor_id") || !s.config.registered(executor, str(t.target(), "agent_id")) {
		return nil, forbidden
	}
	return t, nil
}
