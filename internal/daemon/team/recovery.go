package team

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"sync"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/sessionlock"
	"connie/internal/daemon/team/internal/shared"
	"connie/internal/infra/slogx"
)

// Remember only the fields used to identify and confirm an execution.
// Message bodies, approval tickets and role credentials stay out of the index.
type executionVersion struct {
	kind, work, task, spawn, launch, session, state string
	seq                                             int64
	rewake                                          bool
}

type versions map[string]executionVersion

type inventory struct {
	mu      sync.Mutex
	epoch   string
	bySpace map[string]versions // nil entry denotes local work awaiting startup checks
}

func (i *inventory) reset() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.epoch, i.bySpace = "", nil
}

func (i *inventory) set(space string, state versions) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if state != nil && len(state) == 0 {
		delete(i.bySpace, space)
		return
	}
	i.bySpace[space] = state
}

// The feed reader is the only writer of epoch. Reconnects reuse the inventory.
func (s *service) beginEpoch(epoch string) error {
	if s.inventory.epoch == epoch && s.inventory.bySpace != nil {
		return nil
	}
	if s.inventory.bySpace != nil {
		s.drain()
	}
	initial := make(map[string]versions)
	if s.store != nil {
		spaces, err := s.store.UnfinishedSpaces()
		if err != nil {
			return err
		}
		for _, space := range spaces {
			initial[space] = nil
		}
	}
	s.inventory.epoch, s.inventory.bySpace = epoch, initial
	s.sessions.Open()
	return nil
}

type projectRecovery struct {
	epoch        string
	before, next versions
	claims       []model.Event
	jobs         map[string]*shared.Retry
}

func (s *service) planRecovery(snapshot *ExecutionSnapshot) (map[string]projectRecovery, error) {
	if snapshot == nil {
		return nil, nil
	}
	if snapshot.Epoch == "" {
		return nil, errors.New("missing execution snapshot epoch")
	}
	if err := s.beginEpoch(snapshot.Epoch); err != nil {
		return nil, err
	}
	s.inventory.mu.Lock()
	previous := maps.Clone(s.inventory.bySpace)
	s.inventory.mu.Unlock()
	requests := s.retries.Snapshot()
	// Include previously known projects even if their last claim disappeared.
	changes := make(map[string]projectRecovery, len(previous))
	for space := range previous {
		changes[space] = projectRecovery{}
	}
	for space, jobs := range requests {
		changes[space] = projectRecovery{jobs: jobs}
	}
	for _, w := range snapshot.Claims {
		plan := changes[w.Space]
		plan.claims = append(plan.claims, w)
		changes[w.Space] = plan
	}
	for space, plan := range changes {
		before, known := previous[space]
		if !known {
			before = versions{}
		}
		next := make(versions, len(plan.claims))
		for _, w := range plan.claims {
			next[w.Claim] = executionVersion{w.Kind, w.ID, w.Task, w.Spawn, w.Launch, w.Session, w.State, w.LastSeq, w.Rewake}
		}
		if before != nil && maps.Equal(before, next) && !hasReadyRetry(plan.jobs) {
			delete(changes, space)
			continue
		}
		plan.epoch, plan.before, plan.next = snapshot.Epoch, before, next
		changes[space] = plan
	}
	return changes, nil
}

func (s *service) restoreAndSubmit(ctx context.Context, space string, plan projectRecovery, events Events) {
	barrier := s.sessions.Try(sessionlock.ProjectKey(space), events.Started)
	if barrier == nil {
		events.Inbox.Retry()
		return
	}
	// A later snapshot must see a removal even while this host probe is running.
	s.inventory.set(space, plan.next)
	started, entries, inbox := events.Started, events.Projects[space], events.Inbox
	go func() {
		if err := s.restoreProject(ctx, space, plan); err != nil {
			s.inventory.set(space, plan.before)
			barrier.ReleaseSession()
			slogx.Emit(s.logger, slog.LevelWarn, "daemon", "daemon.session_restore_failed")
			inbox.Retry()
			return
		}
		// Transfer exclusivity directly to each pending session.
		s.submitSessions(ctx, started, space, entries, barrier, inbox)
	}()
}

func hasReadyRetry(jobs map[string]*shared.Retry) bool {
	for _, job := range jobs {
		if job.Ready() {
			return true
		}
	}
	return false
}

func (s *service) restoreProject(ctx context.Context, space string, plan projectRecovery) error {
	before, next, jobs := plan.before, plan.next, plan.jobs
	// A lost response may leave a local work ID without a claim ID.
	missing := make(map[string]bool)
	for id := range before {
		if _, ok := next[id]; !ok {
			missing[id] = true
		}
	}
	for id, job := range jobs {
		if _, ok := next[id]; !ok && job.Ready() {
			missing[id] = true
		}
	}
	var wakes []model.Event
	for _, w := range plan.claims {
		if prev, ok := before[w.Claim]; ok && prev == next[w.Claim] && !jobs[w.Claim].Ready() {
			continue
		}
		switch w.Kind {
		case "task", "spawn":
			if err := s.execution.RestoreExecution(ctx, plan.epoch, w); err != nil {
				return err
			}
		case "wake":
			wakes = append(wakes, w)
		}
	}
	if before == nil || len(missing) > 0 {
		if err := s.checkAbsent(ctx, space, next, missing, before == nil); err != nil {
			return err
		}
	}
	// The coordinator can only resume once Worker evidence has been checked.
	for _, w := range wakes {
		if err := s.confirmRouter(ctx, plan.epoch, w); err != nil {
			return err
		}
	}
	for id, job := range jobs {
		if job.Ready() || before[id] != next[id] {
			s.retries.Done(space, id, job)
		}
	}
	return nil
}

func (s *service) checkAbsent(ctx context.Context, space string, active versions, missing map[string]bool, initial bool) error {
	tasks, launches := make(map[string]bool), make(map[string]bool)
	for _, v := range active {
		switch v.kind {
		case "task":
			tasks[v.task] = true
		case "spawn":
			launches[v.spawn] = true
		}
	}
	for _, table := range []store.Table{store.Queue, store.Launch, store.Router} {
		rows, err := s.store.UnfinishedInSpace(table, space)
		if err != nil {
			return err
		}
		for _, row := range rows {
			var r model.Execution
			if err := json.Unmarshal(row.JSON, &r); err != nil {
				return err
			}
			if !initial && !missing[r.Claim] && !missing[r.Work] {
				continue
			}
			switch table {
			case store.Queue:
				if !tasks[row.ID] {
					err = s.execution.CheckUnclaimedTask(ctx, r)
				}
			case store.Launch:
				if !launches[row.ID] {
					err = s.execution.CheckUnclaimedLaunch(ctx, r)
				}
			case store.Router:
				if active[r.Claim].kind != "wake" {
					err = s.checkMissingRouter(r)
				}
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// A missing claim can also mean that the controller no longer has access.
// Recheck the grant in the same transaction as the execution identity.
func (s *service) checkMissingRouter(r model.Execution) error {
	if r.Claim == "" || s.client == nil {
		return nil
	}
	r.Spec.Space = r.Space
	return s.completeRouter(r.Spec.ExecutionRef(), "")
}

// Consume even stale notices, but retire only the execution that finished.
// A complete snapshot may also establish absence without a corresponding notice.
func (s *service) completeRouter(source model.ExecutionRef, noticeID string) error {
	grant := auth.Digest([]byte(s.client.Token))
	var finished model.Spec
	err := s.store.Transaction(func(tx *store.Tx) error {
		if noticeID != "" {
			if err := tx.Remove(store.Inbox, noticeID); err != nil {
				return err
			}
		}
		var r model.Execution
		found, err := tx.Get(store.Router, source.ProjectID(), &r)
		if err != nil || !found || r.Claim == "" || r.State == "completed" {
			return err
		}
		r.Spec.Space = r.Space
		if r.Spec.ExecutionRef() != source || r.ControllerGrant != grant {
			return nil
		}
		finished = r.Spec
		r.State, r.CredentialPending = "completed", false
		return tx.Save(store.Router, r.ID, r)
	})
	if err == nil && finished.Claim != "" {
		s.coordinator.Retire(finished)
	}
	return err
}

// A changed controller can inspect the execution but cannot resume the old thread.
func (s *service) confirmRouter(ctx context.Context, epoch string, w model.Event) error {
	space := w.Space
	r, found, err := s.store.GetExecution(store.Router, space)
	if err != nil || found && r.State == "completed" {
		return err
	}
	grant := auth.Digest([]byte(s.client.Token))
	if found && r.Claim != w.Claim && (r.Claim != "" || r.Work != w.ID) {
		return nil
	}
	if !found {
		r = model.Execution{ID: space, Space: space, Spec: model.Spec{Claim: w.Claim, Work: w.ID, Session: w.Session}}
	}
	if r.Work == w.ID && r.Claim == "" {
		r.Claim = w.Claim
	}
	same := found && r.ControllerGrant == grant
	if !same {
		r.PendingStartSeq = 0
		r.ControllerGrant = grant
		if err := s.store.SaveExecution(store.Router, r); err != nil {
			return err
		}
	}
	r.Seq = max(r.Seq, w.LastSeq)
	r.Spec.Space = space
	retry := s.retries.Backoff(space, w.Claim)
	var authorize func(ctx context.Context) (string, error)
	if same && w.State == "unknown" && !w.Rewake && r.Claim == w.Claim && r.Session != "" && r.Session == w.Session {
		authorize = func(ctx context.Context) (string, error) {
			return s.client.RouterRecoveryToken(ctx, r.Space, r.Claim)
		}
	}
	proof, err := s.coordinator.Inspect(ctx, r.Spec, r.NativeThread, authorize)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil && proof.Verified && proof.Owned && proof.Claim == w.Claim && proof.Session != "" &&
		(w.Session == "" || proof.Session == w.Session) {
		switch proof.State {
		case "stopped":
			if proof.Session == r.Session {
				r.State, r.CredentialPending = "completed", false
				return s.store.StageEvent(store.Router, r, "stopped", map[string]any{"claim_id": r.Claim, "session_id": r.Session, "verified": true})
			}
		case "running":
			if r.State == "unknown" && w.State != "unknown" && !w.Rewake {
				retry()
			}
			// A pending report from a previous Server cannot confirm this generation.
			if w.State == "unknown" && !w.Rewake && (!r.CredentialPending || r.ReconcileEpoch != epoch) {
				r.ReconcileEpoch = epoch
				r.State, r.Session, r.CredentialPending = "running", proof.Session, true
				if proof.Thread != "" {
					r.NativeThread = proof.Thread
				}
				if err := s.store.StageEvent(store.Router, r, "reconcile", map[string]any{"claim_id": r.Claim, "session_id": r.Session, "state": "running", "verified": true, "server_epoch": epoch}); err != nil {
					return err
				}
			}
			s.client.RegisterCredential(r, auth.Credential{})
			return nil
		}
	}
	if !w.Rewake && r.State != "stopped" {
		retry()
	}
	if r.State == "unknown" || r.State == "stopped" {
		return nil
	}
	r.State = "unknown"
	if w.State == "unknown" {
		return s.store.SaveExecution(store.Router, r)
	}
	return s.store.StageEvent(store.Router, r, "unknown", map[string]any{})
}
