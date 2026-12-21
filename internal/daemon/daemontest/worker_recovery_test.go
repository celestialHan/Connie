package daemontest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/serverapi"
)

func bindRecoveredWorker(t *testing.T, d *testEngine, id string) model.Worker {
	t.Helper()
	var member model.Worker
	err := d.Store.Transaction(func(tx *store.Tx) error {
		found, err := tx.Get(store.Worker, id, &member)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("missing Worker")
		}
		member.Daemon = d.ID
		return tx.Save(store.Worker, member.ID, member)
	})
	if err != nil {
		t.Fatal(err)
	}
	return member
}

type rejectedResumeHost struct{ *recoveryWorker }

func (h rejectedResumeHost) WorkerGrant(session string) (model.Evidence, string, error) {
	return model.Evidence{}, "", runtime.ErrBinding
}

func (h rejectedResumeHost) ResumeWorker(ctx context.Context, spec model.Spec, thread string) (model.Evidence, error) {
	return model.Evidence{}, runtime.ErrRejected
}

func TestIntegrationWorkerResumeRejectionKeepsTaskQueuedAndReportsReason(t *testing.T) {
	synctest.Test(t, checkWorkerResumeRejectionKeepsTaskQueuedAndReportsReason)
}

func checkWorkerResumeRejectionKeepsTaskQueuedAndReportsReason(t *testing.T) {
	f, h, dispatch, space := newWorkerWithHost(t, func(h *recoveryWorker) team.Host { return rejectedResumeHost{h} })
	d := f.Daemon
	task := dispatch("first-task-after-restart")
	var view struct {
		Task struct {
			Worker string `json:"worker_id"`
			State  string
		}
	}
	path := serverapi.Route("workbench", "spaces", space, "tasks", task)
	if err := d.AsRole(t.Context(), "user-test", http.MethodGet, path, "", nil, &view); err != nil {
		t.Fatal(err)
	}
	member := bindRecoveredWorker(t, d, view.Task.Worker)
	launch := model.Execution{ID: "spawn", Space: space, Worker: member.ID, State: "completed", NativeThread: "native-thread",
		Spec: model.Spec{Session: member.Session, CWD: member.CWD, Launch: "launch"}}
	if err := d.Store.SaveExecution(store.Launch, launch); err != nil {
		t.Fatal(err)
	}
	h.binding = model.Evidence{}
	if err := d.notify(t.Context()); err != nil || h.starts != 0 {
		t.Fatalf("rejected resume: starts=%d err=%v", h.starts, err)
	}
	status, code := d.workerStatus(t, member.ID)
	if code != 200 || status["state"] != "unknown" || status["reason"] != "worker_resume_rejected" {
		t.Fatalf("worker status: %d %v", code, status)
	}
	if err := d.AsRole(t.Context(), "user-test", http.MethodGet, path, "", nil, &view); err != nil || view.Task.State != "accepted" {
		t.Fatalf("queued task: %+v, %v", view, err)
	}
}

func TestIntegrationControlledClaimFailureReleasesAndReplaysOriginal(t *testing.T) {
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
			synctest.Test(t, func(t *testing.T) {
				f, h, dispatch, space := newWorkerFixture(t)
				d := f.Daemon
				task := dispatch("task-retry")
				var ids []string
				d.HTTP = serverapi.NewWithClient(d.HTTP.Origin(), &http.Client{Transport: TransportFunc(func(r *http.Request) (*http.Response, error) {
					rec := httptest.NewRecorder()
					if r.URL.Path == serverapi.Route("claims") {
						body, err := r.GetBody()
						if err != nil {
							return nil, err
						}
						defer body.Close()
						var payload object
						if err := json.NewDecoder(body).Decode(&payload); err != nil {
							return nil, err
						}
						ids = append(ids, payload["request_id"].(string))
						if len(ids) == 1 {
							if tc.committed {
								f.API.ServeHTTP(rec, r)
								if rec.Code != http.StatusOK {
									t.Errorf("initial claim did not commit: %d %s", rec.Code, rec.Body)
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
					f.API.ServeHTTP(rec, r)
					return rec.Result(), nil
				})})
				if err := d.notify(t.Context()); err != nil || len(ids) != 1 {
					t.Fatalf("fault was not injected: %v", err)
				}
				r, found, err := d.Store.GetExecution(store.Queue, task)
				if err != nil || !found || r.State != "claiming" || h.reserved != "" || h.starts != 0 {
					t.Fatalf("after failed claim: row=%+v reserved=%s starts=%d err=%v", r, h.reserved, h.starts, err)
				}
				// Emulate a daemon recovering an older claiming row whose host
				// still holds the reservation.
				h.reserved = task
				if tc.lostHost {
					h.binding = model.Evidence{}
				}
				if tc.cancel {
					router, _, err := d.Store.GetExecution(store.Router, space)
					if err != nil {
						t.Fatal(err)
					}
					token, err := d.Role(t.Context(), object{"role": "router", "space_id": space, "claim_id": router.Claim})
					if err != nil {
						t.Fatal(err)
					}
					f.Post(token, serverapi.Route("spaces", space, "tasks", task, "cancel"), "cancel-before-replay", object{"reason": "stop"})
				}

				if err := d.notify(t.Context()); err != nil {
					t.Fatal(err)
				}
				if tc.cancel {
					var serverTask struct{ Task object }
					err := d.AsRole(t.Context(), "user-test", http.MethodGet, serverapi.Route("workbench", "spaces", space, "tasks", task), "", nil, &serverTask)
					if err != nil || serverTask.Task["state"] != "cancelled" ||
						h.starts != 0 || h.reserved != "" || len(ids) != 2 || ids[0] != ids[1] {
						t.Fatalf("cancelled claim replay: task=%v requests=%v starts=%d reserved=%s err=%v", serverTask.Task, ids, h.starts, h.reserved, err)
					}
					return
				}

				if tc.lostHost {
					var serverTask object
					if err := d.AsRole(t.Context(), "user-test", http.MethodGet, serverapi.Route("workbench", "spaces", space, "tasks", task), "", nil, &serverTask); err != nil ||
						serverTask["task"].(map[string]any)["state"] != "failed" || h.starts != 0 || h.reserved != "" {
						t.Fatalf("lost Worker settlement: task=%v starts=%d reserved=%s err=%v", serverTask, h.starts, h.reserved, err)
					}
					return
				}
				if err := d.notify(t.Context()); err != nil || h.starts != 1 || h.reserved != task || len(ids) != 2 || ids[0] != ids[1] {
					t.Fatalf("claim replay: ids=%v starts=%d reserved=%s err=%v", ids, h.starts, h.reserved, err)
				}
			})
		})
	}
}

func TestIntegrationControlledClaimDoesNotRetryAnUnconfirmedHostStart(t *testing.T) {
	synctest.Test(t, checkControlledClaimDoesNotRetryAnUnconfirmedHostStart)
}

func checkControlledClaimDoesNotRetryAnUnconfirmedHostStart(t *testing.T) {
	f, h, dispatch, _ := newWorkerFixture(t)
	h.startErr = context.DeadlineExceeded
	task := dispatch("task-start-unconfirmed")
	for range 2 {
		if err := f.Daemon.notify(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	r, found, err := f.Daemon.Store.GetExecution(store.Queue, task)
	if err != nil || !found || r.State != "unknown" || h.starts != 1 {
		t.Fatalf("unconfirmed start: row=%+v starts=%d err=%v", r, h.starts, err)
	}
}

type interruptedRecoveryWorker struct {
	*recoveryWorker
	facts store.HostFacts
	check func(spec model.Spec, thread, turn string)
}

func (h *interruptedRecoveryWorker) RecoverInterruptedWorker(ctx context.Context, spec model.Spec, thread, turn string) (model.Evidence, error) {
	h.check(spec, thread, turn)
	proof := model.Evidence{Spec: spec, Thread: thread, Turn: turn, State: "cancelled", Verified: true, Owned: true}
	if err := h.facts.Save(proof); err != nil {
		return model.Evidence{}, err
	}
	h.proof = proof
	return proof, nil
}

func TestIntegrationInterruptedWorkerReconcilesWithoutRerunning(t *testing.T) {
	synctest.Test(t, checkInterruptedWorkerReconcilesWithoutRerunning)
}

func checkInterruptedWorkerReconcilesWithoutRerunning(t *testing.T) {
	host := &interruptedRecoveryWorker{}
	f, h, dispatch, space := newWorkerWithHost(t, func(worker *recoveryWorker) team.Host { host.recoveryWorker = worker; return host })
	d := f.Daemon
	host.facts = store.HostFacts{DB: d.Store}
	task := dispatch("interrupted-task")
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, found, err := d.Store.GetExecution(store.Queue, task)
	if err != nil || !found || r.State != "running" {
		t.Fatalf("task start: %+v %v", r, err)
	}
	bindRecoveredWorker(t, d, r.Worker)

	h.proof = model.Evidence{}
	if err = d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, _, err = d.Store.GetExecution(store.Queue, task)
	if err != nil || r.State != "unknown" || r.Turn == "" {
		t.Fatalf("unknown task with retained turn: %+v %v", r, err)
	}
	launch := model.Execution{ID: "spawn", Space: space, Worker: r.Worker, State: "completed",
		Spec: model.Spec{Session: r.Session, CWD: r.CWD, Launch: "launch"}, NativeThread: "original-codex-thread"}
	checks := 0
	host.check = func(spec model.Spec, thread, turn string) {
		checks++
		if spec.Claim != r.Claim || spec.Task != task || spec.Session != r.Session || spec.Space != space ||
			spec.CWD != r.CWD || spec.Launch != launch.Launch || thread != launch.NativeThread || turn != r.Turn {
			t.Errorf("wrong recovery binding: %+v, %q, %q", spec, thread, turn)
		}
	}
	if err = d.notify(t.Context()); err != nil || checks != 0 {
		t.Fatalf("recovery without launch evidence: checks=%d err=%v", checks, err)
	}
	if err = d.Store.SaveExecution(store.Launch, launch); err != nil {
		t.Fatal(err)
	}
	// Only the unresolved claim is scheduled again, without replaying the turn.
	time.Sleep(21 * time.Second)
	synctest.Wait()
	for range 2 {
		if err = d.notify(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	settled, _, err := d.Store.GetExecution(store.Queue, task)
	if err != nil || settled.State != "completed" || checks != 1 || h.reserved != "" || h.starts != 1 {
		t.Fatalf("task was not settled once: row=%+v checks=%d reserved=%q starts=%d err=%v", settled, checks, h.reserved, h.starts, err)
	}
	var serverTask, overview object
	if err = d.AsRole(t.Context(), "user-test", http.MethodGet, serverapi.Route("workbench", "spaces", space, "tasks", task), "", nil, &serverTask); err != nil ||
		serverTask["task"].(map[string]any)["state"] != "cancelled" {
		t.Fatalf("server task: %+v %v", serverTask, err)
	}
	if err = d.AsRole(t.Context(), "user-test", http.MethodGet, serverapi.Route("workbench", "spaces", space), "", nil, &overview); err != nil ||
		overview["space"].(map[string]any)["state"] != "ready" {
		t.Fatalf("space after recovery: %+v %v", overview, err)
	}
}
