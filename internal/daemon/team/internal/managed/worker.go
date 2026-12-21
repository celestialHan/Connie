package managed

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/identity"
)

func (r *host) closeBinding(b *binding) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeBindingLocked(b)
}

func (r *host) closeBindingLocked(b *binding) {
	if b.closed {
		return
	}
	b.closed = true
	b.sessionApprovalID = ""
	b.shellKey = ""
	if b.commandApproval != nil {
		b.commandApproval.cancel()
	}
	b.clearImages()
	b.replyMessageID = ""
	b.clearReplyText()
	for key, candidate := range r.binding {
		if candidate == b {
			delete(r.binding, key)
		}
	}
	if b.deadline != nil {
		b.deadline.Stop()
	}
	if b.connection != nil {
		runtime.Local().CloseSession(b.connection)
	}
	b.active, b.startingTurn, b.proof.Verified = false, false, false
}

// Keep the previous complete capability set visible until both probes finish.
// A Router-only snapshot would cause the daemon to discard Worker deliveries.
func (r *host) publishProfiles(router, worker *profileSnapshot) {
	r.capsMu.Lock()
	defer r.capsMu.Unlock()
	if router != nil {
		r.environment, r.caps = router.environment, router.caps
	}
	if r.worker == nil {
		return
	}
	w := r.worker
	w.capsMu.Lock()
	defer w.capsMu.Unlock()
	if worker != nil {
		w.environment, w.caps = worker.environment, worker.caps
	}
	r.caps.BackgroundSpawn, r.caps.BindExisting, r.caps.InputBusy = false, false, false
	r.caps.Exclusive, r.caps.Steer = false, false
	if w.caps.Resume {
		r.caps.BackgroundSpawn = true
		r.caps.BindExisting, r.caps.InputBusy = true, true
		r.caps.Exclusive, r.caps.Steer = true, true
		if r.caps.Resume {
			r.caps.State, r.caps.Reason = "ready", ""
		}
	} else if r.caps.Resume {
		r.caps.State = "degraded"
		r.caps.Reason = w.caps.Reason
	}
}

func (r *host) Launch(ctx context.Context, s model.Spec) (Evidence, error) {
	return r.bindWorker(ctx, s, nil)
}

// ResumeWorker reopens a proven native thread for an existing background Worker.
func (r *host) ResumeWorker(ctx context.Context, s model.Spec, thread string) (proof Evidence, err error) {
	if r.worker != nil && s.Space != "" {
		defer func() { r.worker.recordRecovery(s.Space, err == nil) }()
	}

	if !identity.ValidID(s.Session) || !identity.ValidID(thread) || s.Space == "" {
		return Evidence{}, ErrBinding
	}
	return r.bindWorker(ctx, s, &thread)
}

func (r *host) bindWorker(ctx context.Context, s model.Spec, resume *string) (Evidence, error) {
	if !s.ApprovedSpawn || s.Space == "" {
		return Evidence{}, ErrBinding
	}
	if r.worker == nil || !r.Probe().BackgroundSpawn || !identity.ValidID(s.Launch) || !r.WithinWorkspace(s.CWD) {
		return Evidence{}, ErrUnavailable
	}
	wr := r.worker
	if s.Session == "" {
		s.Session = identity.ID()
	}
	if s.Claim == "" {
		s.Claim = s.Launch
	}
	b := &binding{pendingRole: s.WorkerRole, proof: Evidence{Spec: s, State: "starting"}, attachProof: identity.ID() + identity.ID()}
	b.workspace = s.CWD
	wr.mu.Lock()
	if wr.closed || wr.binding[s.Session] != nil || wr.binding[s.Claim] != nil || len(wr.binding) >= 48 {
		wr.mu.Unlock()
		return Evidence{}, ErrBinding
	}
	wr.binding[s.Session], wr.binding[s.Claim] = b, b
	wr.mu.Unlock()
	_, err := wr.openBinding(ctx, b, s.CWD, resume)
	if err != nil {
		wr.closeBinding(b)
		return Evidence{}, err
	}
	wr.mu.Lock()
	if !b.workerBinding(s.Session) {
		wr.closeBindingLocked(b)
		wr.mu.Unlock()
		return Evidence{}, ErrUnavailable
	}
	b.workerReady = true
	proof := b.proof
	wr.mu.Unlock()
	return proof, nil
}

func (r *host) WithinWorkspace(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || path != resolved {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	rel, err := filepath.Rel(r.workspace, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func (r *host) Reserve(ctx context.Context, s model.Spec) error {
	if r.worker == nil || s.Task == "" {
		return ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	defer wr.mu.Unlock()
	b := wr.binding[s.Session]
	if !b.workerBinding(s.Session) || !b.workerReady || b.active || b.startingTurn || b.reserved != "" {
		return ErrBusy
	}
	b.reserved = s.Task
	return nil
}

func (r *host) Start(ctx context.Context, s model.Spec) (Evidence, error) {
	if r.worker == nil || s.Claim == "" || s.Task == "" {
		return Evidence{}, ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	b := wr.binding[s.Session]
	if !b.workerBinding(s.Session) || b.reserved != s.Task || !b.workerReady || b.active || b.startingTurn ||
		wr.binding[s.Claim] != nil || s.CWD != b.workspace {
		wr.mu.Unlock()
		return Evidence{}, ErrBinding
	}
	s.Launch = b.proof.Launch
	b.token = s.Credential
	s.Credential = ""
	b.preserveWorkerSessionApproval(s)
	b.proof.Spec = s
	b.proof.State, b.proof.Turn, b.proof.Summary = "starting", "", ""
	wr.binding[s.Claim] = b
	wr.mu.Unlock()
	return wr.startTurn(ctx, b, s.Text, s)
}

func (r *host) Release(s model.Spec) error {
	if r.worker == nil {
		return ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	defer wr.mu.Unlock()
	b := wr.binding[s.Session]
	if b == nil {
		return nil
	}
	if b.reserved != s.Task || s.Task == "" {
		return nil
	}
	if b.active || b.startingTurn {
		return ErrBusy
	}
	b.pendingProof = nil
	b.reserved, b.proof.Task, b.proof.Turn = "", "", ""
	b.token, b.proof.Scope = "", nil
	b.proof.State = "running"
	wr.wakeInboxLocked(b)
	if s.Claim != "" && wr.binding[s.Claim] == b {
		delete(wr.binding, s.Claim)
	}
	return nil
}

func (r *host) Attachment(session string) (Evidence, string, error) {
	if r.worker == nil {
		return Evidence{}, "", ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	b := wr.binding[session]
	if !b.workerBinding(session) || b.active || b.startingTurn || b.reserved != "" {
		wr.mu.Unlock()
		return Evidence{}, "", ErrUnavailable
	}
	proof, secret := b.proof, b.attachProof
	wr.mu.Unlock()
	proof.SessionName = runtime.Local().ReadThreadTitle(wr.home, proof.Thread)
	return proof, secret, nil
}

func (r *host) WorkerGrant(session string) (Evidence, string, error) {
	if r.worker == nil {
		return Evidence{}, "", ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	defer wr.mu.Unlock()
	b := wr.binding[session]
	if !b.workerBinding(session) {
		return Evidence{}, "", ErrBinding
	}
	return b.proof, b.attachProof, nil
}

// workerBinding checks the live, owned session under the Worker host mutex.
func (b *binding) workerBinding(session string) bool {
	if b == nil || b.closed || b.retired || session == "" || b.proof.Session != session || !b.proof.Verified ||
		!b.proof.Owned || b.proof.Thread == "" || b.attachProof == "" || b.connection == nil {
		return false
	}
	select {
	case <-runtime.Local().WatchSessionExit(b.connection):
		return false
	default:
		return true
	}
}
