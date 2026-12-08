package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
	"connie/tests/integration/testserver"
)

type recoveryFixture struct {
	d     *Daemon
	api   testserver.Server
	scope object
	post  func(token, route, request string, body object) object
}

func TestWorkerThreadRecoveryRequiresLaunchOrMatchingTaskEvidence(t *testing.T) {
	d := &Daemon{Store: setupStore(t), ID: "daemon"}
	w := worker{ID: "worker", Space: "space", Session: "session", CWD: "/workspace", Daemon: d.ID}
	launch := row{ID: "spawn", Space: w.Space, Worker: w.ID, State: "completed",
		Spec: host.Spec{Session: w.Session, CWD: w.CWD, Launch: "launch"}}
	if err := d.persist(localstore.Launch, launch); err != nil {
		t.Fatal(err)
	}
	if _, err := d.workerLaunch(w); err != nil {
		t.Fatal(err)
	}
	if _, err := d.workerThread(w, launch); err != host.ErrUnavailable {
		t.Fatalf("unproven Worker thread: %v", err)
	}
	task := row{ID: "task", Space: w.Space, Worker: w.ID, State: "completed", Turn: "turn",
		Spec: host.Spec{Session: w.Session, CWD: w.CWD, Claim: "claim", Task: "task"}}
	if err := d.persist(localstore.Queue, task); err != nil {
		t.Fatal(err)
	}
	proof := host.Evidence{Spec: task.Spec, Thread: "native-thread", Turn: task.Turn, State: "succeeded", Verified: true, Owned: true}
	proof.Space, proof.Launch = w.Space, launch.Launch
	if err := (hostFacts{d.Store}).Save(proof); err != nil {
		t.Fatal(err)
	}
	if thread, err := d.workerThread(w, launch); err != nil || thread != proof.Thread {
		t.Fatalf("legacy Worker recovery: %q, %v", thread, err)
	}
	launch.NativeThread = proof.Thread
	task.State = "unknown"
	if err := d.persist(localstore.Queue, task); err != nil {
		t.Fatal(err)
	}
	if _, err := d.workerThread(w, launch); err != host.ErrUnavailable {
		t.Fatalf("Worker with an unresolved turn should remain blocked: %v", err)
	}
}

func newRecoveryFixture(t *testing.T, runtime host.Host) recoveryFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	scope := object{"directories": []string{root}, "actions": []string{"edit"}}
	cfgJSON, err := json.Marshal(object{"mock": false, "fixture_bearer": "disabled", "executors": []any{}, "mock_sources": []any{}, "artifact_media_types": []string{"text/plain"},
		"collab_credentials": []object{
			{"bearer_hash": digest([]byte("user-test")), "bearer_segments": 1, "role": "user", "subject": "owner"},
			{"bearer_hash": digest([]byte("daemon-test")), "bearer_segments": 1, "role": "daemon",
				"subject": "controller", "owner_id": "owner", "daemon_id": "daemon-a", "scope": scope},
			{"bearer_hash": digest([]byte("other-daemon-grant")), "bearer_segments": 1, "role": "daemon",
				"subject": "controller", "owner_id": "owner", "daemon_id": "daemon-a", "scope": scope},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	api, err := testserver.Open(cfgJSON, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { api.Close(); runtime.Close() })
	d := &Daemon{Store: setupStore(t), Host: runtime, HTTP: localTransport(api), ID: "daemon-a", Token: "daemon-test", Mode: "mock", Workspace: root}
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	post := func(token, route, request string, body object) object {
		t.Helper()
		var out object
		if err := d.asRole(t.Context(), token, http.MethodPost, route, request, body, &out); err != nil {
			t.Fatalf("%s: %v", route, err)
		}
		return out
	}
	return recoveryFixture{d: d, api: api, scope: scope, post: post}
}

func TestDaemonServerIntegrationCooperativeSessionCanReregisterAfterProjectDeletion(t *testing.T) {
	f := newRecoveryFixture(t, host.New(t.Context(), "", "", "app-server", true))
	start := sessionCommand{
		Op: "start_cooperative", Session: "cs_reuse", CWD: f.d.Workspace, Name: "Reused Worker",
		ProjectName: "old project", Request: "old-project", Registration: strings.Repeat("a", 64),
	}
	value, err := f.d.coop(t.Context(), start)
	if err != nil {
		t.Fatal(err)
	}
	old := value.(membership)
	path := collabclient.Route("spaces", old.Space, "cooperative-membership")
	status := object{"session_id": old.Session, "membership_epoch": old.Epoch, "registration_hash": digest([]byte(start.Registration))}
	if current := f.post("daemon-test", path, "membership-status", status); current["state"] != "attached" {
		t.Fatalf("initial membership: %v", current)
	}
	f.post("user-test", collabclient.Route("spaces", old.Space, "delete"), "delete-old", object{})
	if current := f.post("daemon-test", path, "membership-status", status); current["state"] != "detached" {
		t.Fatalf("deleted membership: %v", current)
	}
	current, err := f.d.coop(t.Context(), sessionCommand{
		Op: "cooperative_status", Space: old.Space, Session: old.Session,
		Registration: start.Registration, Epoch: strconv.FormatInt(old.Epoch, 10),
	})
	if err != nil || current.(membership).State != "detached" {
		t.Fatalf("Daemon membership status: %+v, %v", current, err)
	}
	var fault *collabclient.HTTPError
	if err := f.d.asRole(t.Context(), "other-daemon-grant", http.MethodPost, path, "foreign-membership", status, nil); !errors.As(err, &fault) || fault.Status != 403 {
		t.Fatalf("different controller grant could look up the deleted membership: %v", err)
	}
	status["membership_epoch"] = old.Epoch + 1
	if err := f.d.asRole(t.Context(), "daemon-test", http.MethodPost, path, "wrong-epoch", status, nil); !errors.As(err, &fault) || fault.Status != 403 {
		t.Fatalf("incorrect epoch could look up the deleted membership: %v", err)
	}
	start.ProjectName, start.Request, start.Registration = "new project", "new-project", strings.Repeat("b", 64)
	replacement, err := f.d.coop(t.Context(), start)
	if err != nil || replacement.(membership).Space == old.Space || replacement.(membership).State != "attached" {
		t.Fatalf("replacement membership: %+v, %v", replacement, err)
	}
}

func TestDaemonServerIntegrationRouterCapacityAfterFinish(t *testing.T) {
	runtime := host.New(t.Context(), "", "", "app-server", true)
	f := newRecoveryFixture(t, runtime)
	d := f.d
	for n := 1; n <= 4; n++ {
		session := "cs_router_" + strconv.Itoa(n)
		out, err := d.coop(t.Context(), sessionCommand{
			Op: "start_cooperative", Session: session, CWD: d.Workspace, Registration: strings.Repeat("a", 64),
			Name: "Router test", Request: session + ":start", ProjectName: "finish sequential spaces",
		})
		if err != nil {
			t.Fatal(err)
		}
		space := out.(membership).Space
		if err = d.Cycle(t.Context()); err != nil {
			t.Fatal(err)
		}
		r, found, err := d.get(localstore.Router, space)
		if err != nil || !found || r.State != "running" {
			t.Fatalf("wake %d: found=%v row=%+v err=%v", n, found, r, err)
		}
		if n == 4 {
			break
		}
		proof, err := runtime.Inspect(t.Context(), r.Claim)
		if err != nil {
			t.Fatal(err)
		}
		token, err := d.role(t.Context(), object{"role": "router", "space_id": space, "claim_id": r.Claim})
		if err != nil {
			t.Fatal(err)
		}
		if n == 2 {
			// Simulate a committed finish whose reply never reached the daemon.
			f.post(token, collabclient.Route("spaces", space, "finish"), session+":finish", object{"summary": "done"})
			if err := d.Cycle(t.Context()); err != nil {
				t.Fatal(err)
			}
		} else if _, err = d.hostTool(t.Context(), proof, token, session, "finish", map[string]string{"summary": "done"}); err != nil {
			t.Fatal(err)
		}
		r, _, err = d.get(localstore.Router, space)
		if err != nil || r.State != "completed" {
			t.Fatalf("finish %d: %+v, %v", n, r, err)
		}
		if _, err = runtime.Inspect(t.Context(), r.Claim); !errors.Is(err, host.ErrUnavailable) {
			t.Fatalf("finished Router still live: %v", err)
		}
	}
}

type recoveryWorker struct {
	host.Host
	binding   host.Evidence
	proof     host.Evidence
	reserved  string
	launches  int
	takeovers int
	rpcExited bool
	starts    int
	startErr  error
}

func (h *recoveryWorker) Probe() host.Capabilities {
	c := h.Host.Probe()
	c.BackgroundSpawn, c.Exclusive = true, true
	c.BindExisting, c.InputBusy = true, true
	return c
}

func (h *recoveryWorker) Launch(ctx context.Context, spec host.Spec) (host.Evidence, error) {
	h.launches++
	spec.Session = "launched-worker"
	h.binding = host.Evidence{Spec: spec, Thread: "worker-thread", Verified: true, Owned: true}
	return h.binding, nil
}

func (h *recoveryWorker) Refresh(ctx context.Context, spec host.Spec, token string) error {
	if h.launches > 0 && spec.Session == h.binding.Session && token != "" {
		h.binding.Space = spec.Space
		return nil
	}
	return h.Host.Refresh(ctx, spec, token)
}

func (h *recoveryWorker) WithinWorkspace(path string) bool { return true }

func (h *recoveryWorker) Takeover(ctx context.Context, session string) error {
	h.takeovers++
	return nil
}

func (h *recoveryWorker) WorkerGrant(session string) (host.Evidence, string, error) {
	if h.binding.Session != session || h.rpcExited {
		return host.Evidence{}, "", host.ErrUnavailable
	}
	return h.binding, "attachment-proof", nil
}

func (h *recoveryWorker) Attachment(session string) (host.Evidence, string, error) {
	if h.binding.Session != session || h.reserved != "" {
		return host.Evidence{}, "", host.ErrUnavailable
	}
	return h.binding, "attachment-proof", nil
}

func (h *recoveryWorker) Inspect(ctx context.Context, id string) (host.Evidence, error) {
	if id == h.binding.Session {
		return h.binding, nil
	}
	return h.Host.Inspect(ctx, id)
}

func (h *recoveryWorker) Reserve(ctx context.Context, s host.Spec) error {
	if h.reserved != "" || s.Session != h.binding.Session {
		return host.ErrBusy
	}
	h.reserved = s.Task
	return nil
}

func (h *recoveryWorker) Start(ctx context.Context, s host.Spec) (host.Evidence, error) {
	if h.reserved != s.Task {
		return host.Evidence{}, host.ErrBinding
	}
	h.starts++
	if h.startErr != nil {
		return host.Evidence{}, h.startErr
	}
	h.proof = host.Evidence{Spec: s, Turn: "turn-" + strconv.Itoa(h.starts), State: "running", Verified: true, Owned: true}
	return h.proof, nil
}

func (h *recoveryWorker) Reconcile(ctx context.Context, s host.Spec) (host.Evidence, error) {
	if s.Claim != "" && s.Claim == h.proof.Claim {
		return h.proof, nil
	}
	return h.Host.Reconcile(ctx, s)
}

func (h *recoveryWorker) Release(s host.Spec) error {
	if h.reserved == s.Task {
		h.reserved = ""
	}
	return nil
}

func newWorkerFixture(t *testing.T) (recoveryFixture, *recoveryWorker, func(request string) string, string) {
	t.Helper()
	h := &recoveryWorker{Host: host.New(t.Context(), "", "", "app-server", true)}
	f := newRecoveryFixture(t, h)
	d := f.d
	session := "worker-session"
	h.binding = host.Evidence{Spec: host.Spec{Session: session, CWD: d.Workspace},
		Verified: true, Owned: true}
	token, err := d.role(t.Context(), object{"role": "worker", "session_id": session, "create_request": "create", "cwd": d.Workspace, "scope": f.scope})
	if err != nil {
		t.Fatal(err)
	}
	space := f.post(token, collabclient.Route("spaces"), "create", object{"name": "test Worker", "scope": f.scope})["space_id"].(string)
	token, err = d.role(t.Context(), object{"role": "worker", "space_id": space, "session_id": session, "cwd": d.Workspace,
		"attach_proof_hash": digest([]byte("attachment-proof"))})
	if err != nil {
		t.Fatal(err)
	}
	member := f.post(token, collabclient.Route("spaces", space, "attachments"), "attach", object{
		"tool": "codex", "session_id": session, "cwd": d.Workspace, "attach_proof": "attachment-proof",
		"capabilities": object{"bind_existing": true, "input_busy": true, "exclusive_turn": true},
	})
	h.binding.Space = space
	workerID := member["worker_id"].(string)
	saved := worker{ID: workerID, Space: space, Session: session, CWD: d.Workspace, State: "attached"}
	if err := d.Store.Transaction(func(tx *localstore.Tx) error { return tx.Save(localstore.Worker, workerID, saved) }); err != nil {
		t.Fatal(err)
	}
	f.post(token, collabclient.Route("spaces", space, "wake"), "wake", object{})
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	router, _, err := d.get(localstore.Router, space)
	if err != nil {
		t.Fatal(err)
	}
	routerToken, err := d.role(t.Context(), object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	return f, h, func(request string) string {
		t.Helper()
		return f.post(routerToken, collabclient.Route("spaces", space, "tasks"), request, object{
			"worker_id": workerID, "instruction": "run controlled task", "scope": f.scope,
		})["task_id"].(string)
	}, space
}

func TestDaemonServerIntegrationWorkerWithoutSummaryReleasesAfterServerSettlement(t *testing.T) {
	f, h, dispatch, space := newWorkerFixture(t)
	d := f.d
	for _, state := range []string{"succeeded", "failed", "cancelled"} {
		task := dispatch("task-" + state)
		if err := d.Cycle(t.Context()); err != nil || h.reserved != task {
			t.Fatalf("start %s: reserved=%s err=%v", state, h.reserved, err)
		}
		h.proof.State = state
		blockStop := true
		d.HTTP = localTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var event struct{ Kind string }
			if blockStop && r.URL.Path == collabclient.Route("claims", h.proof.Claim, "events") {
				if err := json.NewDecoder(r.Body).Decode(&event); err != nil || event.Kind != "stopped" {
					t.Errorf("unexpected event while stop blocked: %+v, %v", event, err)
				}
				blockStop = false
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			f.api.ServeHTTP(w, r)
		}))
		if err := d.Cycle(t.Context()); err != nil || h.reserved != task {
			t.Fatalf("release before stop ACK: reserved=%s err=%v", h.reserved, err)
		}
		d.HTTP = localTransport(f.api)
		r, _, err := d.get(localstore.Queue, task)
		if err != nil || r.State != "stopped" {
			t.Fatalf("pending stop: %+v %v", r, err)
		}
		eventKey := r.Claim + ":" + strconv.FormatInt(r.Seq, 10)
		if err := d.Store.Transaction(func(tx *localstore.Tx) error {
			var event outgoing
			if _, err := tx.Get(localstore.Outbox, eventKey, &event); err != nil {
				return err
			}
			event.Next = 0
			return tx.Save(localstore.Outbox, eventKey, event)
		}); err != nil {
			t.Fatal(err)
		}
		if err := d.Cycle(t.Context()); err != nil || h.reserved != "" {
			t.Fatalf("release %s: reserved=%s err=%v", state, h.reserved, err)
		}
		r, _, err = d.get(localstore.Queue, task)
		if err != nil || r.State != "completed" {
			t.Fatalf("completed state: %+v %v", r, err)
		}
		var completion localstore.Completion
		if err := d.Store.Transaction(func(tx *localstore.Tx) error {
			_, err := tx.Get(localstore.Host, "completion:"+r.Claim, &completion)
			return err
		}); err != nil || !completion.Released || len(completion.Result) != 0 {
			t.Fatalf("completion: %+v, %v", completion, err)
		}
		var serverTask object
		if err := d.asRole(t.Context(), "user-test", http.MethodGet, collabclient.Route("spaces", space, "tasks", task), "", nil, &serverTask); err != nil || serverTask["task"].(map[string]any)["state"] != state {
			t.Fatalf("server settlement: %v, %v", serverTask, err)
		}
	}
	next := dispatch("task-after-terminal")
	if err := d.Cycle(t.Context()); err != nil || h.reserved != next || h.starts != 4 {
		t.Fatalf("next task: reserved=%s starts=%d err=%v", h.reserved, h.starts, err)
	}
}

func TestDaemonServerIntegrationWorkerResultAfterProgressAndLostAcknowledgement(t *testing.T) {
	f, h, dispatch, space := newWorkerFixture(t)
	d := f.d
	task := dispatch("first-result-task")
	if err := d.Cycle(t.Context()); err != nil || h.reserved != task {
		t.Fatalf("start: reserved=%s err=%v", h.reserved, err)
	}
	path := collabclient.Route("spaces", space, "tasks", task, "reports")
	f.post(h.proof.Credential, path, "task-progress", object{"seq": 1, "kind": "progress", "summary": "working"})
	var fault *collabclient.HTTPError
	err := d.asRole(t.Context(), h.proof.Credential, http.MethodPost, path, "progress-without-seq", object{"kind": "progress"}, nil)
	if !errors.As(err, &fault) || fault.Status != 400 {
		t.Fatalf("progress accepted without a sequence: %v", err)
	}
	next := dispatch("second-result-task")
	h.proof.State, h.proof.Summary = "succeeded", "final answer"
	attempts := 0
	d.HTTP = localTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			f.api.ServeHTTP(w, r)
			return
		}
		attempts++
		res := httptest.NewRecorder()
		f.api.ServeHTTP(res, r)
		var ack struct {
			LastSeq int64 `json:"last_seq"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &ack); err != nil || res.Code != 200 || ack.LastSeq != 2 {
			t.Errorf("result attempt %d: HTTP %d %s, %v", attempts, res.Code, res.Body, err)
		}
		if attempts == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(res.Code)
		_, _ = w.Write(res.Body.Bytes())
	}))
	if err := d.Cycle(t.Context()); err != nil || attempts != 1 || h.reserved != task {
		t.Fatalf("lost result ACK: attempts=%d reserved=%s err=%v", attempts, h.reserved, err)
	}
	if err := d.Cycle(t.Context()); err != nil || attempts != 2 || h.reserved != next || h.starts != 2 {
		t.Fatalf("retry: attempts=%d reserved=%s starts=%d err=%v", attempts, h.reserved, h.starts, err)
	}
	var got struct {
		Result struct{ Summary string }
	}
	if err := d.asRole(t.Context(), "user-test", http.MethodGet, collabclient.Route("spaces", space, "tasks", task), "", nil, &got); err != nil || got.Result.Summary != "final answer" {
		t.Fatalf("stored task result: %+v, %v", got, err)
	}

	// A Daemon upgraded before its Server still supports the old report format.
	path = collabclient.Route("spaces", space, "tasks", next, "reports")
	h.proof.State, h.proof.Summary = "succeeded", "legacy result"
	var sequences []int
	d.HTTP = localTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path {
			var report struct{ Seq int }
			raw, err := io.ReadAll(r.Body)
			if err != nil || json.Unmarshal(raw, &report) != nil {
				t.Error("invalid result request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sequences = append(sequences, report.Seq)
			if report.Seq == 0 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"invalid_request"}`))
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		f.api.ServeHTTP(w, r)
	}))
	if err := d.Cycle(t.Context()); err != nil || !slices.Equal(sequences, []int{0, 1}) {
		t.Fatalf("legacy fallback: sequences=%v reserved=%s err=%v", sequences, h.reserved, err)
	}
	if err := d.Cycle(t.Context()); err != nil || h.reserved != "" || !slices.Equal(sequences, []int{0, 1, 0, 1}) {
		t.Fatalf("legacy release after stop ACK: sequences=%v reserved=%s err=%v", sequences, h.reserved, err)
	}
}

type rejectedResumeHost struct{ *recoveryWorker }

func (h rejectedResumeHost) WorkerGrant(session string) (host.Evidence, string, error) {
	return host.Evidence{}, "", host.ErrBinding
}

func (h rejectedResumeHost) ResumeWorker(ctx context.Context, spec host.Spec, thread string) (host.Evidence, error) {
	return host.Evidence{}, agentadapter.ErrRejected
}

func TestDaemonServerIntegrationWorkerResumeRejectionKeepsTaskQueuedAndReportsReason(t *testing.T) {
	f, h, dispatch, space := newWorkerFixture(t)
	d := f.d
	task := dispatch("first-task-after-restart")
	var view struct {
		Task struct {
			Worker string `json:"worker_id"`
			State  string
		}
	}
	path := collabclient.Route("spaces", space, "tasks", task)
	if err := d.asRole(t.Context(), "user-test", http.MethodGet, path, "", nil, &view); err != nil {
		t.Fatal(err)
	}
	member, found, err := d.worker(view.Task.Worker)
	if err != nil || !found {
		t.Fatalf("worker: %+v, %t, %v", member, found, err)
	}
	member.Daemon = d.ID
	if err := d.Store.Transaction(func(tx *localstore.Tx) error { return tx.Save(localstore.Worker, member.ID, member) }); err != nil {
		t.Fatal(err)
	}
	launch := row{ID: "spawn", Space: space, Worker: member.ID, State: "completed", NativeThread: "native-thread",
		Spec: host.Spec{Session: member.Session, CWD: member.CWD, Launch: "launch"}}
	if err := d.persist(localstore.Launch, launch); err != nil {
		t.Fatal(err)
	}
	d.Host = rejectedResumeHost{h}
	h.binding = host.Evidence{}
	if err := d.Cycle(t.Context()); err != nil || h.starts != 0 {
		t.Fatalf("rejected resume: starts=%d err=%v", h.starts, err)
	}
	status, code := d.workerStatus(t.Context(), member.ID, false)
	if code != 200 || status["state"] != "unknown" || status["reason"] != "worker_resume_rejected" {
		t.Fatalf("worker status: %d %v", code, status)
	}
	if err := d.asRole(t.Context(), "user-test", http.MethodGet, path, "", nil, &view); err != nil || view.Task.State != "accepted" {
		t.Fatalf("queued task: %+v, %v", view, err)
	}
}

func TestDaemonServerIntegrationControlledClaimFailureReleasesAndReplaysOriginal(t *testing.T) {
	for _, tc := range []struct {
		name      string
		committed bool
		fault     error
		lostHost  bool
		cancel    bool
	}{
		{name: "timeout before commit", fault: context.DeadlineExceeded},
		{name: "lost response after commit", committed: true, fault: errors.New("connection reset")},
		{name: "503 before commit"},
		{name: "503 after commit", committed: true},
		{name: "committed before cancellation", committed: true, fault: errors.New("connection reset"), cancel: true},
		{name: "committed before host loss", committed: true, fault: errors.New("connection reset"), lostHost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, h, dispatch, space := newWorkerFixture(t)
			d := f.d
			task := dispatch("task-retry")
			var ids []string
			d.HTTP = collabclient.NewWithClient(d.HTTP.Origin(), &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				if r.URL.Path == collabclient.Route("claims") {
					body, err := r.GetBody()
					if err != nil {
						t.Fatal(err)
					}
					defer body.Close()
					var payload object
					if err := json.NewDecoder(body).Decode(&payload); err != nil {
						t.Fatal(err)
					}
					ids = append(ids, payload["request_id"].(string))
					if len(ids) == 1 {
						if tc.committed {
							f.api.ServeHTTP(rec, r)
							if rec.Code != http.StatusOK {
								t.Fatalf("initial claim did not commit: %d %s", rec.Code, rec.Body)
							}
						}
						if tc.fault != nil {
							return nil, tc.fault
						}
						rec = httptest.NewRecorder()
						rec.WriteHeader(http.StatusServiceUnavailable)
						return rec.Result(), nil
					}
				}
				f.api.ServeHTTP(rec, r)
				return rec.Result(), nil
			})})
			if err := d.Cycle(t.Context()); tc.fault != nil && !errors.Is(err, tc.fault) || tc.fault == nil && err != nil {
				t.Fatalf("fault was not injected: %v", err)
			}
			r, found, err := d.get(localstore.Queue, task)
			if err != nil || !found || r.State != "claiming" || h.reserved != "" || h.starts != 0 {
				t.Fatalf("after failed claim: row=%+v reserved=%s starts=%d err=%v", r, h.reserved, h.starts, err)
			}
			// Emulate a daemon recovering an older claiming row whose host
			// still holds the reservation.
			h.reserved = task
			if tc.lostHost {
				h.binding = host.Evidence{}
			}
			if tc.cancel {
				router, _, err := d.get(localstore.Router, space)
				if err != nil {
					t.Fatal(err)
				}
				token, err := d.role(t.Context(), object{"role": "router", "space_id": space, "claim_id": router.Claim})
				if err != nil {
					t.Fatal(err)
				}
				f.post(token, collabclient.Route("spaces", space, "tasks", task, "cancel"), "cancel-before-replay", object{"reason": "stop"})
			}

			if err := d.Cycle(t.Context()); err != nil {
				t.Fatal(err)
			}
			if tc.cancel {
				var serverTask struct{ Task object }
				err := d.asRole(t.Context(), "user-test", http.MethodGet, collabclient.Route("spaces", space, "tasks", task), "", nil, &serverTask)
				if err != nil || serverTask.Task["state"] != "cancelled" ||
					h.starts != 0 || h.reserved != "" || len(ids) != 2 || ids[0] != ids[1] {
					t.Fatalf("cancelled claim replay: task=%v requests=%v starts=%d reserved=%s err=%v", serverTask.Task, ids, h.starts, h.reserved, err)
				}
				return
			}

			if tc.lostHost {
				var serverTask object
				if err := d.asRole(t.Context(), "user-test", http.MethodGet, collabclient.Route("spaces", space, "tasks", task), "", nil, &serverTask); err != nil ||
					serverTask["task"].(map[string]any)["state"] != "failed" || h.starts != 0 || h.reserved != "" {
					t.Fatalf("lost Worker settlement: task=%v starts=%d reserved=%s err=%v", serverTask, h.starts, h.reserved, err)
				}
				return
			}
			if err := d.Cycle(t.Context()); err != nil || h.starts != 1 || h.reserved != task || len(ids) != 2 || ids[0] != ids[1] {
				t.Fatalf("claim replay: ids=%v starts=%d reserved=%s err=%v", ids, h.starts, h.reserved, err)
			}
		})
	}
}

func TestDaemonServerIntegrationControlledClaimDoesNotRetryAnUnconfirmedHostStart(t *testing.T) {
	f, h, dispatch, _ := newWorkerFixture(t)
	h.startErr = context.DeadlineExceeded
	task := dispatch("task-start-unconfirmed")
	for range 2 {
		if err := f.d.Cycle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	r, found, err := f.d.get(localstore.Queue, task)
	if err != nil || !found || r.State != "unknown" || h.starts != 1 {
		t.Fatalf("unconfirmed start: row=%+v starts=%d err=%v", r, h.starts, err)
	}
}

func TestDaemonServerIntegrationRouterAbsenceUnderDifferentControllerGrant(t *testing.T) {
	f := newRecoveryFixture(t, host.New(t.Context(), "", "", "app-server", true))
	d := f.d
	out, err := d.coop(t.Context(), sessionCommand{Op: "start_cooperative", Session: "cs_grant",
		CWD: d.Workspace, Name: "Grant test", ProjectName: "check grant", Request: "create-space", Registration: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	space := out.(membership).Space
	before, found, err := d.get(localstore.Router, space)
	if err != nil || !found || before.State != "running" {
		t.Fatalf("Router before grant change: %+v, %v", before, err)
	}
	d.Token = "other-daemon-grant"
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, found, err := d.get(localstore.Router, space)
	if err != nil || !found || after.State != before.State || after.Claim != before.Claim {
		t.Fatalf("Router after grant change: %+v, %v", after, err)
	}
	proof, err := d.Host.Inspect(t.Context(), before.Claim)
	if err != nil || !proof.Verified {
		t.Fatalf("original Router was retired: %+v, %v", proof, err)
	}
}

func TestDaemonServerIntegrationBackgroundWorkerStatusAndIntervene(t *testing.T) {
	f, h, submit, space := newWorkerFixture(t)
	d := f.d
	task := submit("background-task")
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, found, err := d.get(localstore.Queue, task)
	if err != nil || !found || h.starts != 1 {
		t.Fatalf("background task did not start: %+v, %v", r, err)
	}
	status, code := d.workerStatus(t.Context(), r.Worker, false)
	if code != 200 || status["state"] != "attached" || status["space_id"] != space ||
		status["visible"] != false || status["intervenable"] != false {
		t.Fatalf("background status: %d %+v", code, status)
	}
	response, code := d.workerStatus(t.Context(), r.Worker, true)
	if code != 409 || response["code"] != "not_intervenable" || h.takeovers != 0 {
		t.Fatalf("background intervention: %d %+v, %d takeovers", code, response, h.takeovers)
	}
	h.rpcExited = true
	if status, code := d.workerStatus(t.Context(), r.Worker, false); code != 200 || status["state"] != "unknown" {
		t.Fatalf("status after RPC exit: %d %+v", code, status)
	}
	h.rpcExited = false
	h.binding.Session = ""
	if status, code := d.workerStatus(t.Context(), r.Worker, false); code != 200 || status["state"] != "unknown" {
		t.Fatalf("status after binding loss: %d %+v", code, status)
	}
}

type workerReadyTestHost struct {
	*recoveryWorker
	lastInput host.Spec
	prompt    string
}

func (h *workerReadyTestHost) Input(ctx context.Context, spec host.Spec, text string, images ...host.Image) (host.Evidence, error) {
	h.lastInput, h.prompt = spec, text
	return h.recoveryWorker.Input(ctx, spec, text, images...)
}

func TestDaemonServerIntegrationApprovedBackgroundSpawnRegistersAndAcceptsWork(t *testing.T) {
	f, h, _, space := newWorkerFixture(t)
	d := f.d
	capture := &workerReadyTestHost{recoveryWorker: h}
	d.Host = capture
	d.Instance = "test-instance"
	router, _, err := d.get(localstore.Router, space)
	if err != nil {
		t.Fatal(err)
	}
	token, err := d.role(t.Context(), object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	message := f.post("user-test", collabclient.Route("spaces", space, "messages"), "ask-for-review", object{"text": "Review the project"})
	original := message["message_id"].(string)
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	spawnRaw, err := d.hostTool(t.Context(), host.Evidence{Spec: capture.lastInput}, token, "request-background-worker", "spawn", map[string]string{
		"role": "reviewer", "cwd": d.Workspace, "tool": "codex", "reason": "review",
	})
	if err != nil {
		t.Fatal(err)
	}
	var spawn object
	if err := json.Unmarshal(spawnRaw.(json.RawMessage), &spawn); err != nil {
		t.Fatal(err)
	}
	id := spawn["spawn_id"].(string)
	if err := d.Cycle(t.Context()); err != nil || h.launches != 0 {
		t.Fatalf("pending spawn: %d launches, %v", h.launches, err)
	}
	var pending object
	if err := d.asRole(t.Context(), token, http.MethodGet, collabclient.Route("spaces", space, "spawns", id), "", nil, &pending); err != nil {
		t.Fatal(err)
	}
	f.post("user-test", collabclient.Route("approvals", id), "approve-background-worker", object{
		"decision": "approve", "binding_hash": pending["binding_hash"],
	})
	for range 2 {
		if err := d.Cycle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	launch, found, err := d.get(localstore.Launch, id)
	if err != nil || !found || launch.State != "completed" || launch.Worker == "" || h.launches != 1 {
		t.Fatalf("background spawn: %+v, %d launches, %v", launch, h.launches, err)
	}
	if status, code := d.workerStatus(t.Context(), launch.Worker, false); code != 200 ||
		status["state"] != "attached" || status["visible"] != false || status["intervenable"] != false {
		t.Fatalf("new Worker status: %d %+v", code, status)
	}
	if capture.lastInput.InboxItem != original || capture.lastInput.ReplyMessageID != "" ||
		!strings.Contains(capture.prompt, "Check workers and space to verify the Worker and avoid duplicate tasks.") ||
		!strings.Contains(capture.prompt, "If the original request included work for the Worker and it is still pending, dispatch it to the worker_id now.") ||
		!strings.Contains(capture.prompt, "If the user only requested starting the Worker, leave it available for a future task.") ||
		strings.Contains(capture.prompt, executeInboxAssignment) ||
		strings.Contains(capture.prompt, "Do not ask the user whether to proceed with already assigned work.") ||
		!strings.Contains(capture.prompt, capture.lastInput.Work) ||
		!strings.Contains(capture.prompt, "Review the project") ||
		!strings.HasPrefix(capture.prompt, expectedCollaborationHeader(space)) ||
		!strings.Contains(capture.prompt, "--ack "+capture.lastInput.Work) {
		t.Fatalf("expected a Router-only continuation: %q, %+v", capture.prompt, capture.lastInput)
	}
	var notice struct {
		Kind string
		Data object
	}
	path := collabclient.Route("spaces", space, "inbox", capture.lastInput.Work)
	if err := d.asRole(t.Context(), token, http.MethodGet, path, "", nil, &notice); err != nil {
		t.Fatal(err)
	}
	if notice.Kind != "worker_ready" || notice.Data["source_item_id"] != original ||
		notice.Data["spawn_id"] != id || notice.Data["worker_id"] != launch.Worker {
		t.Fatalf("missing continuation context: %+v", notice)
	}
	if _, err := d.hostTool(t.Context(), host.Evidence{Spec: capture.lastInput}, token, "dispatch-background-worker", "dispatch", map[string]string{
		"worker": launch.Worker, "instruction": "review",
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.Cycle(t.Context()); err != nil || h.starts != 1 {
		t.Fatalf("background dispatch: %d starts, %v", h.starts, err)
	}
}

type interruptedRecoveryWorker struct {
	*recoveryWorker
	facts hostFacts
	check func(spec host.Spec, thread, turn string)
}

func (h *interruptedRecoveryWorker) RecoverInterruptedWorker(ctx context.Context, spec host.Spec, thread, turn string) (host.Evidence, error) {
	h.check(spec, thread, turn)
	proof := host.Evidence{Spec: spec, Thread: thread, Turn: turn, State: "cancelled", Verified: true, Owned: true}
	if err := h.facts.Save(proof); err != nil {
		return host.Evidence{}, err
	}
	h.proof = proof
	return proof, nil
}

func TestDaemonServerIntegrationInterruptedWorkerReconcilesWithoutRerunning(t *testing.T) {
	f, h, dispatch, space := newWorkerFixture(t)
	d := f.d
	task := dispatch("interrupted-task")
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, found, err := d.get(localstore.Queue, task)
	if err != nil || !found || r.State != "running" {
		t.Fatalf("task start: %+v %v", r, err)
	}
	member, found, err := d.worker(r.Worker)
	if err != nil || !found {
		t.Fatalf("missing Worker: %v", err)
	}
	member.Daemon = d.ID
	if err = d.Store.Transaction(func(tx *localstore.Tx) error { return tx.Save(localstore.Worker, member.ID, member) }); err != nil {
		t.Fatal(err)
	}

	h.proof = host.Evidence{}
	if err = d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, _, err = d.get(localstore.Queue, task)
	if err != nil || r.State != "unknown" || r.Turn == "" {
		t.Fatalf("unknown task with retained turn: %+v %v", r, err)
	}
	launch := row{ID: "spawn", Space: space, Worker: r.Worker, State: "completed",
		Spec: host.Spec{Session: r.Session, CWD: r.CWD, Launch: "launch"}, NativeThread: "original-codex-thread"}
	checks := 0
	d.Host = &interruptedRecoveryWorker{recoveryWorker: h, facts: hostFacts{d.Store}, check: func(spec host.Spec, thread, turn string) {
		checks++
		if spec.Claim != r.Claim || spec.Task != task || spec.Session != r.Session || spec.Space != space ||
			spec.CWD != r.CWD || spec.Launch != launch.Launch || thread != launch.NativeThread || turn != r.Turn {
			t.Fatalf("wrong recovery binding: %+v, %q, %q", spec, thread, turn)
		}
	}}
	if err = d.Cycle(t.Context()); err != nil || checks != 0 {
		t.Fatalf("recovery without launch evidence: checks=%d err=%v", checks, err)
	}
	if err = d.persist(localstore.Launch, launch); err != nil {
		t.Fatal(err)
	}
	delete(d.taskRecoveryAt, r.Claim)
	for range 2 {
		if err = d.Cycle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	settled, _, err := d.get(localstore.Queue, task)
	if err != nil || settled.State != "completed" || checks != 1 || h.reserved != "" || h.starts != 1 {
		t.Fatalf("task was not settled once: row=%+v checks=%d reserved=%q starts=%d err=%v", settled, checks, h.reserved, h.starts, err)
	}
	var serverTask, overview object
	if err = d.asRole(t.Context(), "user-test", http.MethodGet, collabclient.Route("spaces", space, "tasks", task), "", nil, &serverTask); err != nil ||
		serverTask["task"].(map[string]any)["state"] != "cancelled" {
		t.Fatalf("server task: %+v %v", serverTask, err)
	}
	if err = d.asRole(t.Context(), "user-test", http.MethodGet, collabclient.Route("workbench", "spaces", space), "", nil, &overview); err != nil ||
		overview["space"].(map[string]any)["state"] != "ready" {
		t.Fatalf("space after recovery: %+v %v", overview, err)
	}
}
