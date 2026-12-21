package execution

import (
	"testing"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/shared"
)

func TestWorkerThreadRecoveryRequiresLaunchOrMatchingTaskEvidence(t *testing.T) {
	d := &Executor{Resources: shared.Resources{Client: &auth.Client{ID: "daemon"}, Store: daemontest.Store(t)}}
	w := model.Worker{ID: "worker", Space: "space", Session: "session", CWD: "/workspace", Daemon: d.ID}
	launch := model.Execution{ID: "spawn", Space: w.Space, Worker: w.ID, State: "completed",
		Spec: model.Spec{Session: w.Session, CWD: w.CWD, Launch: "launch"}}
	if err := d.Store.SaveExecution(store.Launch, launch); err != nil {
		t.Fatal(err)
	}
	if _, err := d.workerLaunch(w); err != nil {
		t.Fatal(err)
	}
	if _, err := d.workerThread(w, launch); err != runtime.ErrUnavailable {
		t.Fatalf("unproven Worker thread: %v", err)
	}
	task := model.Execution{ID: "task", Space: w.Space, Worker: w.ID, State: "completed", Turn: "turn",
		Spec: model.Spec{Session: w.Session, CWD: w.CWD, Claim: "claim", Task: "task"}}
	if err := d.Store.SaveExecution(store.Queue, task); err != nil {
		t.Fatal(err)
	}
	proof := model.Evidence{Spec: task.Spec, Thread: "native-thread", Turn: task.Turn, State: "succeeded", Verified: true, Owned: true}
	proof.Space, proof.Launch = w.Space, launch.Launch
	if err := (store.HostFacts{DB: d.Store}).Save(proof); err != nil {
		t.Fatal(err)
	}
	if thread, err := d.workerThread(w, launch); err != nil || thread != proof.Thread {
		t.Fatalf("legacy Worker recovery: %q, %v", thread, err)
	}
	launch.NativeThread = proof.Thread
	task.State = "unknown"
	if err := d.Store.SaveExecution(store.Queue, task); err != nil {
		t.Fatal(err)
	}
	if _, err := d.workerThread(w, launch); err != runtime.ErrUnavailable {
		t.Fatalf("Worker with an unresolved turn should remain blocked: %v", err)
	}
}
