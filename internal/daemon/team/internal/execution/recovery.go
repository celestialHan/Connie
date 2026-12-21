package execution

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
)

func terminal(state string) bool {
	return slices.Contains([]string{"completed", "failed", "skipped", "succeeded", "cancelled"}, state)
}

// RestoreExecution checks one durable task or launch against runtime evidence.
func (s *Executor) RestoreExecution(ctx context.Context, epoch string, w model.Event) error {
	var table store.Table
	var id string
	switch w.Kind {
	case "task":
		table, id = store.Queue, w.Task
	case "spawn":
		table, id = store.Launch, w.Spawn
	}
	if id == "" {
		return errors.New("invalid Worker execution identity")
	}
	r, found, err := s.Store.GetExecution(table, id)
	if err != nil {
		return err
	}
	if found && (r.Space != w.Space || r.Claim != w.Claim && (r.Claim != "" || r.Work != w.ID) || terminal(r.State)) {
		return nil
	}
	if !found {
		r = model.Execution{ID: id, Space: w.Space, Spec: model.Spec{Claim: w.Claim, Work: w.ID, Session: w.Session, Task: w.Task, Launch: w.Launch}}
	}
	if table == store.Queue {
		restoreUnconfirmedClaim(&r)
	}
	if r.Work == w.ID && r.Claim == "" {
		r.Claim = w.Claim
	}
	r.Seq = max(r.Seq, w.LastSeq)
	r.Spec.Space = r.Space
	if table == store.Queue {
		if r.State == "claiming" {
			return s.recoverUnstarted(ctx, r, w)
		}
		if r.State == "stopped" {
			s.Completed(r.Task, r.Claim)
			return nil
		}
	}
	retry := s.retries.Backoff(w.Space, w.Claim)
	proof, err := s.Host.Reconcile(ctx, r.Spec)
	if err == nil && table == store.Queue && hasTerminalProof(r, proof) {
		s.Completed(r.Task, r.Claim)
		return nil
	}
	if err == nil && proof.Verified && proof.Owned && proof.Claim == w.Claim && proof.Session != "" &&
		(w.Session == "" || proof.Session == w.Session) && proof.State == "running" {
		if r.State == "unknown" && w.State != "unknown" {
			// The previous unknown event may still be awaiting its ACK.
			retry()
		}
		if table == store.Launch {
			return nil
		}
		// A pending report from a previous Server cannot confirm this generation.
		if w.State == "unknown" && !w.Rewake && (!r.CredentialPending || r.ReconcileEpoch != epoch) {
			r.ReconcileEpoch = epoch
			r.State, r.Session, r.Turn, r.CredentialPending = "running", proof.Session, proof.Turn, true
			evidence := turnEvidence(r)
			evidence["state"], evidence["verified"], evidence["server_epoch"] = "running", true, epoch
			if err := s.Store.StageEvent(table, r, "reconcile", evidence); err != nil {
				return err
			}
		}
		s.RegisterCredential(r, auth.Credential{})
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	retry()
	if table == store.Queue && r.Turn != "" {
		s.Completed(r.Task, r.Claim)
	}
	if r.State == "unknown" {
		return nil
	}
	r.State = "unknown"
	if w.State == "unknown" {
		return s.Store.SaveExecution(table, r)
	}
	return s.reportUnknown(r, w)
}

// A missing claim alone never proves that the execution stopped.
func (s *Executor) CheckUnclaimedTask(ctx context.Context, r model.Execution) error {
	if terminal(r.State) {
		return nil
	}
	restoreUnconfirmedClaim(&r)
	if r.State == "claiming" {
		return s.recoverMissingClaim(r)
	}
	if r.Claim != "" {
		s.Completed(r.Task, r.Claim)
	}
	return s.checkExecution(ctx, store.Queue, r)
}

func (s *Executor) CheckUnclaimedLaunch(ctx context.Context, r model.Execution) error {
	return s.checkExecution(ctx, store.Launch, r)
}

func (s *Executor) checkExecution(ctx context.Context, table store.Table, r model.Execution) error {
	if !slices.Contains([]string{"claiming", "consuming", "starting", "running"}, r.State) {
		return nil
	}
	if r.Claim != "" {
		proof, err := s.Host.Reconcile(ctx, r.Spec)
		if err == nil && proof.Verified && proof.Owned && proof.Claim == r.Claim && proof.Session == r.Session {
			return nil
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r.State = "unknown"
	return s.Store.SaveExecution(table, r)
}

// Independent projects may resume sessions concurrently.
type workerRecovery struct {
	workerRetryAt  sync.Map
	taskRecoveryAt sync.Map // claim -> next recovery time
}

func (d *Executor) resumeWorker(ctx context.Context, w model.Worker) error {
	rt, ok := d.Host.(managed.WorkerResumer)
	value, _ := d.recovery.workerRetryAt.Load(w.ID)
	deadlineAt, _ := value.(time.Time)
	if !ok || time.Now().Before(deadlineAt) {
		return runtime.ErrUnavailable
	}
	d.recovery.workerRetryAt.Store(w.ID, time.Now().Add(10*time.Second))
	launch, err := d.workerLaunch(w)
	if err != nil {
		return err
	}
	thread, err := d.workerThread(w, launch)
	if err != nil {
		return err
	}
	spec := model.Spec{Launch: launch.Launch, Session: w.Session, Space: w.Space, CWD: w.CWD, Scope: w.Scope, ApprovedSpawn: true, WorkerRole: launch.WorkerRole}
	deadline, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	proof, err := rt.ResumeWorker(deadline, spec, thread)
	if err != nil {
		if errors.Is(err, runtime.ErrRejected) {
			if err := d.Store.Transaction(func(tx *store.Tx) error {
				return tx.Save(store.Diagnostics, "worker-recovery:"+w.ID, object{"reason": "worker_resume_rejected"})
			}); err != nil {
				return err
			}
			return runtime.ErrUnavailable
		}
		return err
	}
	if !proof.Owned || !proof.Verified || proof.Visible || proof.Thread != thread ||
		proof.Session != w.Session || proof.Launch != launch.Launch || proof.CWD != w.CWD || proof.Space != w.Space {
		return runtime.ErrUnavailable
	}
	d.recovery.workerRetryAt.Delete(w.ID)
	if launch.NativeThread == "" {
		launch.NativeThread = thread
		if err := d.Store.SaveExecution(store.Launch, launch); err != nil {
			return err
		}
	}
	return d.Store.Transaction(func(tx *store.Tx) error {
		return tx.Remove(store.Diagnostics, "worker-recovery:"+w.ID)
	})
}

func (d *Executor) workerLaunch(w model.Worker) (model.Execution, error) {
	records, err := d.Store.Rows(store.Launch)
	if err != nil {
		return model.Execution{}, err
	}
	var launch model.Execution
	for _, record := range records {
		var candidate model.Execution
		if err := json.Unmarshal(record.JSON, &candidate); err != nil {
			return model.Execution{}, err
		}
		if candidate.State != "completed" || candidate.Worker != w.ID || candidate.Space != w.Space ||
			candidate.Session != w.Session || candidate.CWD != w.CWD || candidate.Launch == "" {
			continue
		}
		if launch.ID != "" {
			return model.Execution{}, runtime.ErrUnavailable
		}
		launch = candidate
	}
	if launch.ID == "" || w.Daemon != d.ID {
		return model.Execution{}, runtime.ErrUnavailable
	}
	return launch, nil
}

func (d *Executor) workerThread(w model.Worker, launch model.Execution) (string, error) {
	records, err := d.Store.Rows(store.Queue)
	if err != nil {
		return "", err
	}
	thread := launch.NativeThread
	for _, record := range records {
		var task model.Execution
		if err := json.Unmarshal(record.JSON, &task); err != nil {
			return "", err
		}
		if task.Worker != w.ID || task.Space != w.Space || task.Session != w.Session || task.CWD != w.CWD || task.Claim == "" {
			continue
		}
		switch task.State {
		case "starting", "running", "unknown":
			// This task may have started before the binding was lost.
			return "", runtime.ErrUnavailable
		case "completed":
			if launch.NativeThread != "" || task.Turn == "" {
				continue
			}
			// Older launches can only be identified by an exact, durable
			// task receipt. Workers may share a workspace directory.
			proof, err := (store.HostFacts{DB: d.Store}).Load(task.Claim)
			if err != nil && !errors.Is(err, runtime.ErrUnavailable) {
				return "", err
			}
			if err != nil || !proof.Verified || !proof.Owned || proof.Thread == "" ||
				proof.Space != w.Space || proof.Session != w.Session || proof.CWD != w.CWD || proof.Launch != launch.Launch ||
				proof.Claim != task.Claim || proof.Task != task.Task || proof.Turn != task.Turn {
				continue
			}
			if thread != "" && thread != proof.Thread {
				return "", runtime.ErrUnavailable
			}
			thread = proof.Thread
		}
	}
	if thread == "" {
		return "", runtime.ErrUnavailable
	}
	return thread, nil
}

func (d *Executor) recoverInterruptedTask(ctx context.Context, task model.Execution) (model.Evidence, error) {
	rt, ok := d.Host.(managed.InterruptedWorkerRecovery)
	deadlineValue, _ := d.recovery.taskRecoveryAt.Load(task.Claim)
	retryAt, _ := deadlineValue.(time.Time)
	if !ok || task.Worker == "" || time.Now().Before(retryAt) {
		return model.Evidence{}, runtime.ErrUnavailable
	}
	d.recovery.taskRecoveryAt.Store(task.Claim, time.Now().Add(10*time.Second))
	member, found, err := d.Store.GetWorker(task.Worker)
	if err != nil {
		return model.Evidence{}, err
	}
	if !found || member.ID != task.Worker || member.Session != task.Session ||
		member.Space != task.Space || member.CWD == "" || (task.CWD != "" && member.CWD != task.CWD) {
		return model.Evidence{}, runtime.ErrBinding
	}
	launch, err := d.workerLaunch(member)
	if err != nil {
		return model.Evidence{}, err
	}
	if launch.NativeThread == "" || (task.Launch != "" && task.Launch != launch.Launch) {
		return model.Evidence{}, runtime.ErrBinding
	}
	spec := task.Spec
	spec.Space, spec.Launch, spec.CWD = task.Space, launch.Launch, member.CWD
	return rt.RecoverInterruptedWorker(ctx, spec, launch.NativeThread, task.Turn)
}

// Earlier Go daemons could mark an unacknowledged claim unknown before
// assigning a claim ID. Start always required a durable claim ID.
func restoreUnconfirmedClaim(r *model.Execution) {
	if r.Kind == "task" && r.State == "unknown" && r.Claim == "" && r.Work != "" && r.Turn == "" {
		r.State = "claiming"
	}
}

func (d *Executor) recoverMissingClaim(r model.Execution) error {
	if err := d.releaseUnstarted(r.Spec); err != nil {
		return err
	}
	if r.Claim != "" {
		r.State = "completed"
	}
	return d.Store.SaveExecution(store.Queue, r)
}

func (d *Executor) releaseUnstarted(spec model.Spec) error {
	if h, ok := d.Host.(managed.WorkerHost); ok {
		if err := h.Release(spec); err != nil && !errors.Is(err, runtime.ErrBusy) && !errors.Is(err, runtime.ErrUnavailable) {
			return err
		}
	}
	return nil
}

func (d *Executor) recoverUnstarted(ctx context.Context, r model.Execution, w model.Event) error {
	if r.Work != w.ID || r.Claim != w.Claim || r.Session != w.Session {
		return runtime.ErrBinding
	}
	if err := d.releaseUnstarted(r.Spec); err != nil {
		return err
	}
	member, found, err := d.Store.GetWorker(r.Worker)
	if err != nil {
		return err
	}
	binding, err := d.Host.Inspect(ctx, r.Session)
	if w.State == "claimed" && !r.Cancel && found && member.State == "attached" &&
		member.Session == r.Session && member.Space == r.Space && member.CWD == r.CWD && allowsTaskDirectory(r.CWD, w.Scope) &&
		err == nil && binding.Verified && binding.Owned && binding.Session == r.Session && binding.CWD == r.CWD {
		return d.Store.SaveExecution(store.Queue, r)
	}
	// A claiming row precedes the durable Start boundary. A lost Worker,
	// cancellation, or stale grant can be settled without a native turn.
	return d.settleUnstartedTask(r)
}

func (d *Executor) reportUnknown(r model.Execution, w model.Event) error {
	if w.Kind == "task" {
		return d.Store.StageEvent(store.Queue, r, "unknown", object{"claim_id": r.Claim, "session_id": r.Session, "task_id": r.Task})
	}
	if r.Launch == "" {
		return d.Store.SaveExecution(store.Launch, r)
	}
	return d.Store.StageEvent(store.Launch, r, "unknown", object{"launch_id": r.Launch})
}
