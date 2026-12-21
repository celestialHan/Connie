package managed

import (
	"context"
	"path/filepath"
	"testing"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
)

func TestBusySessionWakesInboxOnceWhenIdle(t *testing.T) {
	spec := model.Spec{Session: "router", Claim: "claim"}
	b := &binding{proof: Evidence{Spec: spec, Verified: true}, startingTurn: true}
	rt := &host{mode: "mock", binding: map[string]*binding{"claim": b}}
	wakes := 0
	rt.ConfigureIdle(func() { wakes++ })
	if !rt.DeferReminder(spec) {
		t.Fatal("starting session accepted a reminder")
	}
	b.startingTurn, b.active = false, true
	if !rt.DeferReminder(spec) || !rt.DeferReminder(spec) || wakes != 0 {
		t.Fatal("live reminders did not coalesce")
	}
	if got := BindDestination(rt, spec)(t.Context(), runtime.Input{Text: "read inbox"}); got.Status != runtime.Deferred {
		t.Fatal("turn admission did not recheck idle state")
	}
	rt.complete(b, "succeeded")
	if wakes != 1 || rt.DeferReminder(spec) {
		t.Fatal("idle Router did not resume pending mail", wakes)
	}
	spec = model.Spec{Session: "worker", Task: "task"}
	b = &binding{proof: Evidence{Spec: spec}, reserved: spec.Task, active: true}
	rt.worker = &host{binding: map[string]*binding{"worker": b}, onIdle: rt.onIdle}
	if !rt.DeferReminder(model.Spec{Session: "worker"}) {
		t.Fatal("busy Worker accepted a reminder")
	}
	rt.worker.complete(b, "succeeded")
	if wakes != 1 || !rt.DeferReminder(spec) {
		t.Fatal("task completion woke the inbox before session release")
	}
	if err := rt.Release(spec); err != nil || wakes != 2 || rt.DeferReminder(spec) {
		t.Fatal("released Worker did not resume pending mail", err, wakes)
	}
}

func TestBindingExitNotifiesOnlyCurrentExecution(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		role                         string
		task                         string
		retire, close, replace, want bool
	}{
		{name: "router", role: "router", want: true},
		{name: "active Worker", role: "worker", task: "task", want: true},
		{name: "released Worker", role: "worker"},
		{name: "intentional retirement", role: "router", retire: true},
		{name: "shutdown", role: "router", close: true},
		{name: "stale transport", role: "router", replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := newRoleHost(t.Context(), "", "", tc.role, true)
			defer rt.Close()
			b := &binding{workerReady: tc.role == "worker", retired: tc.retire, proof: Evidence{
				Spec: model.Spec{Space: "s", Claim: "c", Task: tc.task}, Verified: true, Owned: true}}
			rt.binding["c"] = b
			if tc.replace {
				rt.binding["c"] = &binding{}
			}
			got := 0
			rt.ConfigureWorkerLoss(func(space, claim, task string) {
				if tc.role != "worker" || space != "s" || claim != "c" || task != tc.task {
					t.Fatal("wrong Worker")
				}
				got++
			})
			rt.ConfigureRouterLoss(func(space, claim string) {
				if tc.role != "router" || space != "s" || claim != "c" {
					t.Fatal("wrong execution")
				}
				got++
			})
			if tc.close {
				rt.Close()
			}
			rt.bindingExited(b)
			rt.bindingExited(b)
			if (got == 1) != tc.want || got > 1 {
				t.Fatalf("unexpected notifications: %d", got)
			}
		})
	}
}

type transientFacts struct {
	workerResultRecorder
	attempts int
}

func (f *transientFacts) Save(proof Evidence) error {
	f.attempts++
	if f.attempts == 1 {
		return ErrUnavailable
	}
	return f.workerResultRecorder.Save(proof)
}

func TestExecutionLossRetriesOriginalTerminalWrite(t *testing.T) {
	base, _, profiles := profileFixture(t)
	t.Setenv("CONNIE_CODEX_BIN", filepath.Join(base, "missing"))
	cfg := Config{
		RouterHome: profiles.home, RouterWork: filepath.Join(base, "work"),
		WorkerHome: profiles.worker.home, Workspace: base,
		ServerOrigin: "http://127.0.0.1:8788", AgentSocket: filepath.Join(base, "control.sock"),
	}
	rt := newHost(t.Context(), cfg)
	defer rt.Close()
	if rt.worker == nil || rt.workspace != base || rt.worker.home != cfg.WorkerHome ||
		rt.worker.serverOrigin != cfg.ServerOrigin || rt.worker.agentSocket != cfg.AgentSocket {
		t.Fatal("Worker was not configured at construction")
	}
	hooks := rt.GetHooks()
	facts := &transientFacts{}
	hooks.ConfigureFacts(facts)
	losses, wakes := 0, 0
	hooks.ConfigureIdle(func() { wakes++ })
	hooks.ConfigureWorkerLoss(func(space, claim, task string) {
		if space != "s" || claim != "c" || task != "t" {
			t.Error("lost the original task identity")
		}
		losses++
	})
	spec := model.Spec{Space: "s", Session: "member", Claim: "c", Task: "t"}
	b := &binding{active: true, reminderPending: true, summary: "original", proof: Evidence{
		Spec: spec, Verified: true, Owned: true, Thread: "thread", Turn: "turn", State: "running"}}
	rt.worker.binding["c"] = b
	rt.worker.notification(b, runtime.Event{Kind: runtime.TurnCompleted, ThreadID: "thread", TurnID: "turn", State: "succeeded"})
	if wakes != 1 || losses != 1 || b.proof.State != "unknown" || facts.proof.State != "" {
		t.Fatal("failed write was not isolated")
	}
	got, err := rt.Reconcile(t.Context(), spec)
	if err != nil || got.State != "succeeded" || got.Summary != "original" || facts.proof.Turn != "turn" || facts.attempts != 2 {
		t.Fatalf("lost terminal proof: %+v %v", got, err)
	}
}

type deliveryHost struct {
	Host
	proof   model.Evidence
	err     error
	steered bool
	images  int
}

func (h *deliveryHost) Input(ctx context.Context, spec model.Spec, text string, images ...Image) (model.Evidence, error) {
	h.images = len(images)
	return h.proof, h.err
}

func (h *deliveryHost) Steer(ctx context.Context, spec model.Spec, text string) (model.Evidence, error) {
	h.steered = true
	return h.proof, h.err
}

func TestDeliverVerifiesSessionAndWork(t *testing.T) {
	spec := model.Spec{Session: "session", Claim: "claim", Work: "message"}
	valid := model.Evidence{Spec: spec, Verified: true}
	h := &deliveryHost{proof: valid}
	send := BindDestination(h, spec)
	if got := send(t.Context(), runtime.Input{Images: []Image{{}}}); got.Status != runtime.Delivered || h.images != 1 {
		t.Fatal("image input was not delivered", got)
	}
	for _, change := range []func(proof *model.Evidence){
		func(proof *model.Evidence) { proof.Work = "other" },
		func(proof *model.Evidence) { proof.Session = "other" },
		func(proof *model.Evidence) { proof.Claim = "other" },
		func(proof *model.Evidence) { proof.Verified = false },
	} {
		h.proof = valid
		change(&h.proof)
		if got := send(t.Context(), runtime.Input{}); got.Status != runtime.Unconfirmed {
			t.Fatal("accepted mismatched evidence", got)
		}
	}
	h.proof = valid
	for cause, want := range map[error]runtime.DeliveryStatus{ErrBusy: runtime.Deferred, runtime.ErrRejected: runtime.Rejected, ErrUnavailable: runtime.Unconfirmed} {
		h.err = cause
		if got := send(t.Context(), runtime.Input{}); got.Status != want {
			t.Fatalf("delivery error %v gave %v, want %v", cause, got.Status, want)
		}
	}
}

func TestDeliverSteerVerifiesActiveSession(t *testing.T) {
	spec := model.Spec{Session: "session", Claim: "claim", Work: "steer"}
	h := &deliveryHost{proof: model.Evidence{Spec: spec, Verified: true, Turn: "turn"}}
	h.proof.Work = "original"
	send := BindDestination(h, spec)
	result := send(t.Context(), runtime.Input{Text: "update", Steer: true})
	if result.Status != runtime.Delivered || !h.steered || result.Turn != "turn" {
		t.Fatal("steer lost active turn", result)
	}
	h.proof.Session = "other"
	if got := send(t.Context(), runtime.Input{Steer: true}); got.Status != runtime.Unconfirmed {
		t.Fatal("accepted a different session", got)
	}
}
