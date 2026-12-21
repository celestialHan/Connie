package daemontest

import (
	"context"
	"strconv"
	"testing"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/serverapi"
)

type recoveryWorker struct {
	team.Host
	binding   model.Evidence
	proof     model.Evidence
	reserved  string
	launches  int
	rpcExited bool
	starts    int
	startErr  error
}

func (h *recoveryWorker) Probe() runtime.Capabilities {
	c := h.Host.Probe()
	c.BackgroundSpawn, c.Exclusive = true, true
	c.BindExisting, c.InputBusy = true, true
	return c
}

func (h *recoveryWorker) Launch(ctx context.Context, spec model.Spec) (model.Evidence, error) {
	h.launches++
	spec.Session = "launched-worker"
	h.binding = model.Evidence{Spec: spec, Thread: "worker-thread", State: "running", Verified: true, Owned: true}
	return h.binding, nil
}

func (h *recoveryWorker) Refresh(ctx context.Context, spec model.Spec, token string) error {
	if h.launches > 0 && spec.Session == h.binding.Session && token != "" {
		h.binding.Space = spec.Space
		return nil
	}
	return h.Host.Refresh(ctx, spec, token)
}

func (h *recoveryWorker) WithinWorkspace(path string) bool { return true }

func (h *recoveryWorker) WorkerGrant(session string) (model.Evidence, string, error) {
	if h.binding.Session != session || h.rpcExited {
		return model.Evidence{}, "", runtime.ErrUnavailable
	}
	return h.binding, "attachment-proof", nil
}

func (h *recoveryWorker) Attachment(session string) (model.Evidence, string, error) {
	if h.binding.Session != session || h.reserved != "" {
		return model.Evidence{}, "", runtime.ErrUnavailable
	}
	return h.binding, "attachment-proof", nil
}

func (h *recoveryWorker) Inspect(ctx context.Context, id string) (model.Evidence, error) {
	if id == h.binding.Session {
		return h.binding, nil
	}
	return h.Host.Inspect(ctx, id)
}

func (h *recoveryWorker) Reserve(ctx context.Context, s model.Spec) error {
	if h.reserved != "" || s.Session != h.binding.Session {
		return runtime.ErrBusy
	}
	h.reserved = s.Task
	return nil
}

func (h *recoveryWorker) Start(ctx context.Context, s model.Spec) (model.Evidence, error) {
	if h.reserved != s.Task {
		return model.Evidence{}, runtime.ErrBinding
	}
	h.starts++
	if h.startErr != nil {
		return model.Evidence{}, h.startErr
	}
	h.proof = model.Evidence{Spec: s, Turn: "turn-" + strconv.Itoa(h.starts), State: "running", Verified: true, Owned: true}
	return h.proof, nil
}

func (h *recoveryWorker) Reconcile(ctx context.Context, s model.Spec) (model.Evidence, error) {
	if s.Launch != "" && s.Launch == h.binding.Launch && s.Claim == h.binding.Claim && s.Session == h.binding.Session {
		return h.binding, nil
	}
	if s.Claim != "" && s.Claim == h.proof.Claim {
		return h.proof, nil
	}
	return h.Host.Reconcile(ctx, s)
}

func (h *recoveryWorker) Release(s model.Spec) error {
	if h.reserved == s.Task {
		h.reserved = ""
	}
	return nil
}

func newWorkerFixture(t *testing.T) (*projectFixture, *recoveryWorker, func(request string) string, string) {
	t.Helper()
	return newWorkerWithHost(t, nil)
}

func newWorkerWithHost(t *testing.T, wrap func(worker *recoveryWorker) team.Host) (*projectFixture, *recoveryWorker, func(request string) string, string) {
	t.Helper()
	h := &recoveryWorker{}
	f := newProject(t, func(base team.Host) team.Host {
		h.Host = base
		if wrap != nil {
			return wrap(h)
		}
		return h
	})
	d := f.Daemon
	sessionID := "worker-session"
	h.binding = model.Evidence{Spec: model.Spec{Session: sessionID, CWD: d.Workspace},
		Verified: true, Owned: true}
	space := f.Post("user-test", serverapi.Route("workbench", "spaces"), "create", object{"name": "test Worker"})["space_id"].(string)
	token, err := d.Role(t.Context(), object{"role": "worker", "space_id": space, "session_id": sessionID, "cwd": d.Workspace,
		"attach_proof_hash": auth.Digest([]byte("attachment-proof"))})
	if err != nil {
		t.Fatal(err)
	}
	member := f.Post(token, serverapi.Route("spaces", space, "attachments"), "attach", object{
		"tool": "codex", "session_id": sessionID, "cwd": d.Workspace, "attach_proof": "attachment-proof",
		"capabilities": object{"bind_existing": true, "input_busy": true, "exclusive_turn": true},
	})
	h.binding.Space, h.binding.Credential = space, token
	workerID := member["worker_id"].(string)
	saved := model.Worker{ID: workerID, Space: space, Session: sessionID, CWD: d.Workspace, State: "attached"}
	if err := d.Store.Transaction(func(tx *store.Tx) error { return tx.Save(store.Worker, workerID, saved) }); err != nil {
		t.Fatal(err)
	}
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	router, _, err := d.Store.GetExecution(store.Router, space)
	if err != nil {
		t.Fatal(err)
	}
	routerToken, err := d.Role(t.Context(), object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	return f, h, func(request string) string {
		t.Helper()
		return f.Post(routerToken, serverapi.Route("spaces", space, "tasks"), request, object{
			"worker_id": workerID, "instruction": "run controlled task", "scope": f.Scope,
		})["task_id"].(string)
	}, space
}
