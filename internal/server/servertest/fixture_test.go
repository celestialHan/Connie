package servertest

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"connie/internal/infra/jsonx"
	"connie/internal/server"
	"connie/internal/server/dal"
	"connie/internal/server/handler/auth"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

var rules = coordination.NewRules()

type Object = model.Object
type API = server.Server
type Options = server.Options
type WorkbenchRequest = auth.Request
type FeishuApp = model.FeishuApp
type FeishuDelivery = model.FeishuDelivery
type FeishuConfirmationBinding = model.FeishuConfirmationBinding
type FeishuConfirmationResolver = model.FeishuConfirmationResolver

const loginHeader = auth.LoginHeader

var (
	forbidden = model.Forbidden
	notFound  = model.NotFound
	conflict  = model.Conflict
	expired   = model.Expired
	tooLarge  = model.TooLarge
)

type testServer struct {
	t                      *testing.T
	app                    *API
	storage                *sql.DB
	registry               coordination.Registry
	opts                   Options
	db, messageAttachments string
}

func newTestServer(t *testing.T, options Options) *testServer {
	t.Helper()
	work := t.TempDir()
	r := &testServer{
		t: t, registry: make(coordination.Registry), opts: options,
		db:                 filepath.Join(work, "server.db"),
		messageAttachments: filepath.Join(work, "message-attachments"),
	}
	r.reopen()
	t.Cleanup(func() { _ = r.app.Close() })
	return r
}

func (r *testServer) reopen() {
	r.t.Helper()
	if r.app != nil {
		if err := r.storage.Close(); err != nil {
			r.t.Fatal(err)
		}
		if err := r.app.Close(); err != nil {
			r.t.Fatal(err)
		}
	}
	app, err := server.Open(r.registry, r.db, r.messageAttachments, r.opts)
	if err != nil {
		r.t.Fatal(err)
	}
	r.app = app
	// Use a separate connection for fixture data without exposing the API connection pool.
	r.storage = openDatabase(r.t, filepath.Dir(r.db))
}

func (r *testServer) transact(ctx context.Context, apply func(tx *sql.Tx) error) error {
	return dal.TransactEvents(ctx, r.storage, apply, r.app.Push.Wake, func(stage string) { r.t.Log(stage) })
}

func (r *testServer) request(method, path, token, media string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if method == http.MethodPost && strings.HasPrefix(path, "/v1/collab/workbench/") {
		req.Host = "127.0.0.1"
		req.Header.Set("Origin", "http://"+req.Host)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if media != "" {
		req.Header.Set("Content-Type", media)
	}
	w := httptest.NewRecorder()
	r.app.ServeHTTP(w, req)
	return w
}

func (r *testServer) expect(w *httptest.ResponseRecorder, code int) {
	r.t.Helper()
	if w.Code != code || w.Header().Get("Cache-Control") != "no-store" || (code == 204 && w.Body.Len() != 0) {
		r.t.Fatalf("expected %d, got %d %s", code, w.Code, w.Body.String())
	}
}

// openDatabase opens the same SQLite schema used by a Server, with no network listeners.
func openDatabase(t *testing.T, root string) *sql.DB {
	t.Helper()
	storage, _, err := dal.Open(filepath.Join(root, "server.db"), filepath.Join(root, "message-attachments"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { storage.DB.Close() })
	return storage.DB
}

// Seed an event through the same transactional store used by live requests.
func (l *collabL1) withSpace(apply func(req coordination.Request, tx *sql.Tx) error) {
	l.t.Helper()
	id := strings.TrimPrefix(l.space, "/spaces/")
	if err := l.transact(l.t.Context(), func(tx *sql.Tx) error {
		space, err := dal.CollabGet(tx, dal.Spaces, id)
		if err != nil {
			return err
		}
		req := coordination.NewRequest(&model.CollabInput{Space: space, Now: l.now.UnixMilli(), Params: map[string]string{"space": id}}, l.registry, l.app.ServerEpoch, tx, l.storage)
		return apply(req, tx)
	}); err != nil {
		l.t.Fatal(err)
	}
}

func (l *collabL1) queueRouterWake() Object {
	l.t.Helper()
	var wake Object
	l.withSpace(func(req coordination.Request, tx *sql.Tx) error {
		if err := req.QueueIdleRouterWake(); err != nil {
			return err
		}
		var raw []byte
		if err := tx.QueryRow("SELECT data FROM collab_event WHERE space_id=? AND kind='wake' ORDER BY cursor DESC LIMIT 1", req.Input().Params["space"]).Scan(&raw); err != nil {
			return err
		}
		var err error
		wake, err = dal.CollabObject(raw)
		return err
	})
	return wake
}

// Persisted questions from older clients must remain readable and answerable.
func (l *collabL1) legacyQuestion(workerID, text string) Object {
	l.t.Helper()
	var item Object
	l.withSpace(func(req coordination.Request, tx *sql.Tx) error {
		w, err := dal.CollabGet(tx, dal.Workers, workerID)
		if err != nil {
			return err
		}
		item, err = req.Notice("question", Object{"text": text, "worker_id": workerID,
			"question_epoch": jsonx.Num(w, "membership_epoch"), "attach_mode": w["attach_mode"], "delivery_state": "queued"})
		return err
	})
	return item
}
