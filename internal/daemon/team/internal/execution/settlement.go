package execution

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/serverapi"
)

// Keep only notified claims in memory. Recovery resubmits durable evidence.
// A committed event ACK can race the transition to awaitAck.
type settlementQueue struct {
	mu      sync.Mutex
	pending map[string]*settlementJob
	wake    chan struct{}
}

type settlementState uint8

const (
	retrySettlement settlementState = iota
	awaitAck
	settledTask
)

type settlementJob struct {
	waiting  bool
	task     string
	at       time.Time
	sending  bool
	notified bool
	resubmit bool
}

func newSettlementQueue() *settlementQueue {
	return &settlementQueue{pending: make(map[string]*settlementJob), wake: make(chan struct{}, 1)}
}

func (q *settlementQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *settlementQueue) submit(task, claim string) {
	if task == "" || claim == "" {
		return
	}
	q.mu.Lock()
	if r := q.pending[claim]; r == nil {
		q.pending[claim] = &settlementJob{task: task}
	} else if r.sending && r.task == task {
		// Evidence may have arrived after the in-flight check read the store.
		r.resubmit = true
	}
	q.mu.Unlock()
	q.signal()
}

func (q *settlementQueue) acknowledge(claim string) {
	q.mu.Lock()
	r := q.pending[claim]
	if r != nil {
		r.waiting = false
		r.at = time.Time{}
		r.notified = r.sending
	}
	q.mu.Unlock()
	if r != nil {
		q.signal()
	}
}

func (q *settlementQueue) run(ctx context.Context, settle func(ctx context.Context, task, claim string) settlementState) {
	var jobs sync.WaitGroup
	defer jobs.Wait()
	var retry <-chan time.Time
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
		case <-retry:
		}
		q.mu.Lock()
		var next time.Time
		for claim, r := range q.pending {
			if r.sending || r.waiting {
				continue
			}
			if time.Now().Before(r.at) {
				if next.IsZero() || r.at.Before(next) {
					next = r.at
				}
				continue
			}
			r.sending, r.resubmit = true, false
			jobs.Go(func() {
				state := settle(ctx, r.task, claim)
				q.mu.Lock()
				if state == settledTask && !r.resubmit {
					delete(q.pending, claim)
				} else {
					r.sending = false
					if state == settledTask {
						r.at = time.Time{}
					} else if state == awaitAck {
						r.waiting = !r.notified
						r.at = time.Time{}
					} else {
						r.at = time.Now().Add(2 * time.Second)
					}
					r.notified = false
				}
				q.mu.Unlock()
				q.signal()
			})
		}
		q.mu.Unlock()
		retry = nil
		if !next.IsZero() {
			retry = time.After(time.Until(next))
		}
	}
}

func (s *Executor) RunSettlements(ctx context.Context) {
	s.settlements.run(ctx, s.reportTask)
}

func (s *Executor) AcknowledgeClaim(claim string) {
	s.settlements.acknowledge(claim)
}

func (s *Executor) Completed(task, claim string) {
	s.settlements.submit(task, claim)
}

func (s *Executor) reportTask(ctx context.Context, task, claim string) settlementState {
	r, found, err := s.Store.GetExecution(store.Queue, task)
	if err != nil {
		return retrySettlement
	}
	if !found || r.Claim != claim || r.State == "completed" {
		return settledTask
	}
	lock := s.sessions.AcquireSession(ctx, r.Space, r.Session)
	if lock == nil {
		return retrySettlement
	}
	state, completed := s.completeTask(ctx, task, claim, r.Session)
	lock.ReleaseSession()
	if completed && s.resync != nil {
		s.resync()
	}
	return state
}

// Re-read after admission. A late notification cannot settle a replacement claim.
func (d *Executor) completeTask(ctx context.Context, task, claim, session string) (state settlementState, released bool) {
	r, found, err := d.Store.GetExecution(store.Queue, task)
	if err != nil {
		return retrySettlement, false
	}
	if !found || r.Claim == "" || r.Claim != claim || r.Session != session || r.Task != task || r.State == "completed" {
		return settledTask, false
	}
	proof, err := d.Host.Reconcile(ctx, r.Spec)
	if (err != nil || !hasTerminalProof(r, proof)) && r.State == "unknown" && r.Turn != "" {
		proof, err = d.recoverInterruptedTask(ctx, r)
	}
	if err != nil || !hasTerminalProof(r, proof) {
		// A stopped row must finish reporting even if its evidence is
		// temporarily unavailable. Unknown turns wait for new execution evidence.
		if r.State == "stopped" || err != nil && r.State != "unknown" {
			return retrySettlement, false
		}
		return settledTask, false
	}
	r.Turn = proof.Turn
	if r.State == "starting" {
		r.State = "running"
		if err = d.Store.StageEvent(store.Queue, r, "started", turnEvidence(r)); err != nil {
			return retrySettlement, false
		}
		r.Seq++
	}
	if r.CWD == "" && r.Worker != "" {
		member, found, err := d.Store.GetWorker(r.Worker)
		if err != nil {
			return retrySettlement, false
		}
		if found && member.Session == r.Session && member.Space == r.Space {
			r.CWD = member.CWD
		}
	}
	evidence := turnEvidence(r)
	evidence["state"], evidence["verified"] = proof.State, true
	raw, err := json.Marshal(evidence)
	if err != nil {
		return retrySettlement, false
	}
	if proof.Summary == "" {
		err = d.Store.ObserveStoppedWithoutResult(r.Claim, raw)
	} else {
		err = d.Store.ObserveCompletion(r.Claim, "stopped", raw)
	}
	if err != nil {
		return retrySettlement, false
	}
	if r.State != "stopped" {
		kind := "stopped"
		if r.State == "unknown" {
			kind = "reconcile"
		}
		r.State = "stopped"
		if err = d.Store.StageEvent(store.Queue, r, kind, evidence); err != nil {
			return retrySettlement, false
		}
		// A committed stop ACK wakes the report queue.
		return awaitAck, false
	}
	settled, err := d.Store.EventAcknowledged(r.Claim, r.Seq)
	if err != nil {
		return retrySettlement, false
	}
	if !settled {
		return awaitAck, false
	}
	if proof.Summary != "" {
		if err := d.reportResult(ctx, r, proof.Summary, evidence); err != nil {
			return retrySettlement, false
		}
	}
	if h, ok := d.Host.(managed.WorkerHost); ok {
		if err = h.Release(r.Spec); err != nil && !errors.Is(err, runtime.ErrUnavailable) {
			return retrySettlement, false
		}
	}
	if err = d.Store.ConfirmRelease(r.Claim); err != nil {
		return retrySettlement, false
	}
	r.State = "completed"
	d.recovery.taskRecoveryAt.Delete(r.Claim)
	if err = d.Store.SaveExecution(store.Queue, r); err != nil {
		return retrySettlement, false
	}
	return settledTask, true
}

func hasTerminalProof(r model.Execution, proof model.Evidence) bool {
	return proof.Verified && proof.Owned && proof.Claim == r.Claim && proof.Task == r.Task &&
		proof.Session == r.Session && proof.Turn != "" && (r.Turn == "" || proof.Turn == r.Turn) &&
		slices.Contains([]string{"succeeded", "failed", "cancelled"}, proof.State)
}

func (d *Executor) reportResult(ctx context.Context, r model.Execution, text string, evidence object) error {
	token, err := d.Role(ctx, object{"role": "worker", "space_id": r.Space, "session_id": r.Session, "cwd": r.CWD,
		"task_id": r.Task, "claim_id": r.Claim})
	if err != nil {
		return err
	}
	result := object{"kind": "result", "summary": text, "evidence": evidence}
	path := serverapi.Route("spaces", r.Space, "tasks", r.Task, "reports")
	err = d.AsRole(ctx, token, http.MethodPost, path, auth.Digest([]byte("codex-result-append:"+r.Claim)), result, nil)
	var fault *serverapi.HTTPError
	if errors.As(err, &fault) && fault.Status == http.StatusBadRequest && fault.Code == "invalid_request" {
		// Older servers require an explicit sequence. Keep their original request key for retries.
		result["seq"] = 1
		err = d.AsRole(ctx, token, http.MethodPost, path, auth.Digest([]byte("codex-result:"+r.Claim)), result, nil)
	}
	if err != nil {
		return err
	}
	summary, err := json.Marshal(object{"summary": text, "evidence": evidence})
	if err != nil {
		return err
	}
	return d.Store.ObserveCompletion(r.Claim, "result", summary)
}
