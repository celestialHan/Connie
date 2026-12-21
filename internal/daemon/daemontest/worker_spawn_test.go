package daemontest

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/serverapi"
)

func (d *testEngine) workerStatus(t *testing.T, id string) (object, int) {
	t.Helper()
	raw, err := json.Marshal(object{"op": "worker_status", "worker_id": id})
	if err != nil {
		t.Fatal(err)
	}
	out, status := d.Dispatcher.DispatchIPC(t.Context(), raw)
	body, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var response object
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	return response, status
}

func TestIntegrationBackgroundWorkerStatus(t *testing.T) {
	synctest.Test(t, checkBackgroundWorkerStatus)
}

func checkBackgroundWorkerStatus(t *testing.T) {
	f, h, submit, space := newWorkerFixture(t)
	d := f.Daemon
	task := submit("background-task")
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, found, err := d.Store.GetExecution(store.Queue, task)
	if err != nil || !found || h.starts != 1 {
		t.Fatalf("background task did not start: %+v, %v", r, err)
	}
	status, code := d.workerStatus(t, r.Worker)
	if code != 200 || status["state"] != "attached" || status["space_id"] != space ||
		status["visible"] != false {
		t.Fatalf("background status: %d %+v", code, status)
	}
	h.rpcExited = true
	if status, code := d.workerStatus(t, r.Worker); code != 200 || status["state"] != "unknown" {
		t.Fatalf("status after RPC exit: %d %+v", code, status)
	}
	h.rpcExited = false
	h.binding.Session = ""
	if status, code := d.workerStatus(t, r.Worker); code != 200 || status["state"] != "unknown" {
		t.Fatalf("status after binding loss: %d %+v", code, status)
	}
}

type workerReadyTestHost struct {
	*recoveryWorker
	lastInput model.Spec
	prompt    string
}

func (h *workerReadyTestHost) Input(ctx context.Context, spec model.Spec, text string, images ...runtime.Image) (model.Evidence, error) {
	h.lastInput, h.prompt = spec, text
	return h.recoveryWorker.Input(ctx, spec, text, images...)
}

func TestIntegrationApprovedBackgroundSpawnRegistersAndAcceptsWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { checkApprovedBackgroundSpawnRegistersAndAcceptsWork(t, false) })
}

func TestIntegrationDelayedSpawnConfirmationDoesNotRelaunchWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { checkApprovedBackgroundSpawnRegistersAndAcceptsWork(t, true) })
}

func checkApprovedBackgroundSpawnRegistersAndAcceptsWork(t *testing.T, delay bool) {
	capture := &workerReadyTestHost{}
	f, h, _, space := newWorkerWithHost(t, func(worker *recoveryWorker) team.Host { capture.recoveryWorker = worker; return capture })
	d := f.Daemon
	var blockConfirmation atomic.Bool
	if delay {
		d.HTTP = HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if blockConfirmation.Load() && strings.Contains(r.URL.Path, "/claims/") && strings.HasSuffix(r.URL.Path, "/events") {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			f.API.ServeHTTP(w, r)
		}))
	}
	router, _, err := d.Store.GetExecution(store.Router, space)
	if err != nil {
		t.Fatal(err)
	}
	token, err := d.Role(t.Context(), object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	message := f.Post("user-test", serverapi.Route("workbench", "spaces", space, "messages"), "ask-for-review", object{"text": "Review the project"})
	original := message["message_id"].(string)
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.Post(token, serverapi.Route("spaces", space, "inbox", original, "ack"), "inbox:"+original, object{})
	spawn := d.routerPost(t, capture.lastInput, "spawns", "request-background-worker", object{
		"role": "reviewer", "cwd": d.Workspace, "tool": "codex", "reason": "review",
	})
	id := spawn["spawn_id"].(string)
	if err := d.notify(t.Context()); err != nil || h.launches != 0 {
		t.Fatalf("pending spawn: %d launches, %v", h.launches, err)
	}
	var pending object
	if err := d.AsRole(t.Context(), "user-test", http.MethodGet, serverapi.Route("workbench", "spaces", space, "spawns", id), "", nil, &pending); err != nil {
		t.Fatal(err)
	}
	f.Post("user-test", serverapi.Route("approvals", id), "approve-background-worker", object{
		"decision": "approve", "binding_hash": pending["binding_hash"],
	})
	if delay {
		blockConfirmation.Store(true)
		if err := d.notify(t.Context()); err != nil {
			t.Fatal(err)
		}
		launch, found, err := d.Store.GetExecution(store.Launch, id)
		if err != nil || !found || h.launches != 1 || launch.State != "running" || launch.Worker != "" || launch.PendingStartSeq == 0 {
			t.Fatalf("Worker attached without confirmation: %+v, launches=%d, %v", launch, h.launches, err)
		}
		blockConfirmation.Store(false)
		time.Sleep(time.Second)
		synctest.Wait()
		launch, found, err = d.Store.GetExecution(store.Launch, id)
		if err != nil || !found || h.launches != 1 || launch.State != "completed" || launch.PendingStartSeq != 0 {
			t.Fatalf("delayed confirmation did not finish the original launch: %+v, launches=%d, %v", launch, h.launches, err)
		}
	}
	for range 2 {
		if err := d.notify(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	launch, found, err := d.Store.GetExecution(store.Launch, id)
	if err != nil || !found || launch.State != "completed" || launch.Worker == "" || h.launches != 1 {
		t.Fatalf("background spawn: %+v, %d launches, %v", launch, h.launches, err)
	}
	if !h.binding.ApprovedSpawn || h.binding.Space != space || h.binding.CWD != d.Workspace || h.binding.WorkerRole != "reviewer" {
		t.Fatal("Worker launch did not preserve the approved space, directory and role")
	}
	if status, code := d.workerStatus(t, launch.Worker); code != 200 ||
		status["state"] != "attached" || status["visible"] != false {
		t.Fatalf("new Worker status: %d %+v", code, status)
	}
	if capture.lastInput.InboxItem != original || capture.lastInput.ReplyMessageID != "" ||
		!strings.Contains(capture.prompt, "Verify live assignments") ||
		!strings.Contains(capture.prompt, "dispatch only unfinished work from the original request") ||
		!strings.Contains(capture.prompt, "If only a launch was requested, keep the Worker available.") ||
		strings.Contains(capture.prompt, blanketAuthorization) ||
		strings.Contains(capture.prompt, "Do not ask the user whether to proceed with already assigned work.") ||
		!strings.Contains(capture.prompt, capture.lastInput.Work) ||
		strings.Contains(capture.prompt, "Review the project") || !strings.Contains(capture.prompt, "connie inbox.") ||
		!strings.HasPrefix(capture.prompt, expectedCollaborationHeader(space)) ||
		!strings.Contains(capture.prompt, "item="+capture.lastInput.Work) {
		t.Fatalf("expected a Router-only continuation: %q, %+v", capture.prompt, capture.lastInput)
	}
	var notice struct {
		Kind string
		Data object
	}
	path := serverapi.Route("spaces", space, "inbox", capture.lastInput.Work)
	if err := d.AsRole(t.Context(), token, http.MethodGet, path, "", nil, &notice); err != nil {
		t.Fatal(err)
	}
	if notice.Kind != "worker_ready" || notice.Data["source_item_id"] != original ||
		notice.Data["spawn_id"] != id || notice.Data["worker_id"] != launch.Worker {
		t.Fatalf("missing continuation context: %+v", notice)
	}
	d.routerPost(t, capture.lastInput, "tasks", "dispatch-background-worker", object{
		"worker_id": launch.Worker, "instruction": "review",
	})
	if err := d.notify(t.Context()); err != nil || h.starts != 1 {
		t.Fatalf("background dispatch: %d starts, %v", h.starts, err)
	}
}
