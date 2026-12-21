// Package managed binds project roles to verified runtime sessions.
package managed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/identity"
	"connie/internal/infra/privatefs"
)

type host struct {
	role, serverOrigin    string
	routerReplies         RouterReplyRecorder
	onIdle                func()
	onRouterLost          func(space, claim string)
	onWorkerLost          func(space, claim, task string)
	workerApprovalRequest WorkerApprovalRequest
	agentSocket           string

	workspace   string
	worker      *host
	store       Facts
	ctx         context.Context
	mode        string
	caps        Capabilities
	capsMu      sync.RWMutex
	loginMu     sync.Mutex
	profileMu   sync.Mutex
	recovery    map[string]bool
	home, cwd   string
	environment *runtime.Environment
	mu          sync.Mutex
	closed      bool
	binding     map[string]*binding
}

type binding struct {
	pendingRole                  string
	imageDir                     string
	replyMessageID, replyItemID  string
	replyBuf                     strings.Builder
	replyCapped, replyCommentary bool
	workerFinal, workerFinalTurn string
	inboxItem                    string

	commandApproval   *pendingCommandApproval
	sessionApprovalID string
	shellKey          string
	approvalReview    string
	reviewDecision    string
	reviewTurn        string

	closed          bool
	retired         bool
	interrupting    bool
	deadline        *time.Timer
	attachProof     string
	workspace       string
	reserved        string
	workerReady     bool
	active          bool
	reminderPending bool
	startingTurn    bool
	terminalTurn    string
	terminalState   string
	summary         string
	proof           Evidence
	pendingProof    *Evidence
	connection      *runtime.Session
	token           string
}

func (r *host) Mode() string { return r.mode }

func (r *host) Probe() Capabilities {
	r.capsMu.RLock()
	defer r.capsMu.RUnlock()
	return r.caps
}

func (r *host) StartRouter(ctx context.Context, s model.Spec) (Evidence, error) {
	if !r.Probe().Resume || s.Claim == "" {
		return Evidence{}, ErrUnavailable
	}
	if s.Session == "" {
		s.Session = identity.ID()
	}
	if s.CWD == "" {
		s.CWD = r.cwd
	}
	if r.mode == "real" && r.Probe().Backend == "app-server" {
		if s.CWD != r.cwd || !identity.ValidID(s.Session) || privatefs.CheckDirectory(r.cwd) != nil {
			return Evidence{}, ErrBinding
		}
		s.CWD = filepath.Join(r.cwd, s.Session)
		if err := os.Mkdir(s.CWD, 0700); err != nil && !os.IsExist(err) {
			return Evidence{}, err
		}
		if err := privatefs.CheckDirectory(s.CWD); err != nil {
			return Evidence{}, err
		}
	}
	r.mu.Lock()
	if r.closed || r.binding[s.Claim] != nil {
		r.mu.Unlock()
		return Evidence{}, ErrBinding
	}
	b := &binding{proof: Evidence{Spec: s, State: "starting"}, token: s.Credential}
	b.proof.Credential = ""
	r.binding[s.Claim] = b
	r.mu.Unlock()
	if r.mode == "mock" {
		r.mu.Lock()
		b.proof.State, b.proof.Source, b.proof.Verified, b.proof.Owned = "running", "explicit_mock", true, true
		proof := b.proof
		r.mu.Unlock()
		return proof, nil
	}
	proof, err := r.openBinding(ctx, b, s.CWD, nil)
	if err != nil {
		r.closeBinding(b)
	}
	return proof, err
}

// ResumeRouter rebinds an existing native thread in the Router workspace.
func (r *host) ResumeRouter(ctx context.Context, s model.Spec, thread string) (proof Evidence, err error) {
	if r != nil && s.Space != "" {
		defer func() { r.recordRecovery(s.Space, err == nil) }()
	}

	if r.mode != "real" || r.role != "router" || r.Probe().Backend != "app-server" || !r.Probe().Resume {
		return Evidence{}, ErrUnavailable
	}
	if !identity.ValidID(s.Session) || s.Claim == "" || s.Space == "" || s.Credential == "" ||
		thread != "" && !identity.ValidID(thread) {
		return Evidence{}, ErrBinding
	}
	cwd := filepath.Join(r.cwd, s.Session)
	if privatefs.CheckDirectory(cwd) != nil || (s.CWD != "" && s.CWD != cwd) {
		return Evidence{}, ErrBinding
	}
	s.CWD = cwd
	b := &binding{proof: Evidence{Spec: s, State: "starting"}, token: s.Credential}
	b.proof.Credential = ""
	r.mu.Lock()
	if r.closed || r.binding[s.Claim] != nil {
		r.mu.Unlock()
		return Evidence{}, ErrBinding
	}
	r.binding[s.Claim] = b
	r.mu.Unlock()
	proof, err = r.openBinding(ctx, b, cwd, &thread)
	if err != nil {
		r.closeBinding(b)
	}
	return proof, err
}

func (r *host) Inspect(ctx context.Context, claim string) (Evidence, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[claim]
	if b == nil || !b.proof.Verified {
		if r.worker != nil {
			return r.worker.Inspect(ctx, claim)
		}
		return Evidence{}, ErrUnavailable
	}
	if b.connection != nil {
		select {
		case <-runtime.Local().WatchSessionExit(b.connection):
			return Evidence{}, ErrUnavailable
		default:
		}
	}
	return b.proof, nil
}

func (r *host) Input(ctx context.Context, s model.Spec, text string, images ...Image) (Evidence, error) {
	if s.Claim == "" && r.worker != nil {
		return r.worker.Input(ctx, s, text, images...)
	}
	if s.Claim == "" {
		s.Claim = s.Session
	}
	r.mu.Lock()
	b := r.binding[s.Claim]
	if b == nil || b.proof.Session != s.Session || !b.proof.Verified {
		r.mu.Unlock()
		return Evidence{}, ErrBinding
	}
	if b.active || b.startingTurn || r.role == "worker" && (!b.workerReady || b.reserved != "") {
		r.mu.Unlock()
		return Evidence{}, ErrBusy
	}
	if r.mode == "mock" {
		proof := b.proof
		r.mu.Unlock()
		proof.Work, proof.State = s.Work, "delivered"
		return proof, nil
	}
	r.mu.Unlock()
	proof, err := r.startTurn(ctx, b, text, s, images...)
	if err != nil {
		return Evidence{}, err
	}
	proof.Work, proof.State = s.Work, "delivered"
	return proof, nil
}

func (r *host) turn(s model.Spec) (*runtime.Session, Evidence, error) {
	if r.worker != nil && (s.Task != "" || s.Claim == "") {
		if s.Claim == "" {
			s.Claim = s.Session
		}
		return r.worker.turn(s)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[s.Claim]
	if b == nil || b.connection == nil || s.Session != b.proof.Session || s.Task != b.proof.Task || b.proof.Turn == "" || !b.active {
		return nil, Evidence{}, ErrBinding
	}
	if s.InboxItem != "" {
		b.inboxItem = s.InboxItem
	}
	return b.connection, b.proof, nil
}

func (r *host) Steer(ctx context.Context, s model.Spec, text string) (Evidence, error) {
	connection, proof, err := r.turn(s)
	if err != nil {
		return Evidence{}, err
	}
	turn, err := runtime.Local().SteerTurn(ctx, connection, proof.Thread, proof.Turn, text)
	if err != nil {
		return Evidence{}, err
	}
	if turn != proof.Turn {
		return Evidence{}, ErrBinding
	}
	return proof, nil
}

func (r *host) Interrupt(ctx context.Context, s model.Spec, expectedTurn string) error {
	connection, proof, err := r.turn(s)
	if err != nil {
		return err
	}
	if !proof.Verified || !proof.Owned || proof.Claim != s.Claim || proof.Turn != expectedTurn {
		return ErrBinding
	}
	owner := r
	if r.worker != nil && (s.Task != "" || s.Claim == "") {
		owner = r.worker
	}
	owner.mu.Lock()
	key := s.Claim
	if key == "" {
		key = s.Session
	}
	if b := owner.binding[key]; b != nil && b.proof.Turn == proof.Turn {
		b.interrupting = true
		if b.commandApproval != nil {
			b.commandApproval.cancel()
		}
	}
	owner.mu.Unlock()
	return runtime.Local().InterruptTurn(ctx, connection, proof.Thread, proof.Turn)
}

func (r *host) Reconcile(ctx context.Context, s model.Spec) (Evidence, error) {
	if s.Task != "" && r.store != nil {
		proof, err := r.store.Load(s.Claim)
		if err == nil && proof.Verified && proof.Owned && proof.Task == s.Task && proof.Session == s.Session {
			return proof, nil
		}
	}
	if s.Task != "" {
		owner := r
		if r.worker != nil {
			owner = r.worker
		}
		if proof, found, err := owner.retryTerminalProof(s); found {
			return proof, err
		}
	}
	proof, err := r.Inspect(ctx, s.Claim)
	if err != nil {
		return Evidence{}, err
	}
	if s.Session != "" && proof.Session != s.Session || proof.Task != s.Task {
		return Evidence{}, ErrBinding
	}
	return proof, nil
}

func (r *host) Refresh(ctx context.Context, s model.Spec, token string) error {
	if r.worker != nil && (s.Task != "" || s.Claim == "") {
		return r.worker.Refresh(ctx, s, token)
	}
	if s.Claim == "" {
		s.Claim = s.Session
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[s.Claim]
	if b == nil || s.Session != b.proof.Session || s.Task != "" && b.proof.Task != "" && s.Task != b.proof.Task || token == "" {
		return ErrBinding
	}
	b.token = token
	if r.role == "worker" && s.MemberEpoch > 0 {
		b.preserveWorkerSessionApproval(s)
		b.proof.MemberEpoch = s.MemberEpoch
	}
	if s.Worker != "" {
		b.proof.Worker = s.Worker
	}
	if s.Space != "" {
		b.proof.Space = s.Space
		b.proof.Scope = s.Scope
	}
	return nil
}

func (r *host) Close() {
	if r.worker != nil {
		r.worker.Close()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	for _, b := range r.binding {
		r.closeBindingLocked(b)
	}
}

// RetireRouter closes a finished Router after its current turn can receive the finish reply.
func (r *host) RetireRouter(s model.Spec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[s.Claim]
	if b == nil || b.proof.Session != s.Session || b.proof.Space != s.Space {
		return
	}
	b.retired = true
	b.sessionApprovalID = ""
	if b.commandApproval != nil {
		b.commandApproval.cancel()
	}
	if !b.active && !b.startingTurn {
		r.closeBindingLocked(b)
	}
}

// InvalidateCredentials clears all live grants while the daemon reconciles
// the new Server epoch. The session and active native turn are preserved.
func (r *host) InvalidateCredentials() {
	if r.worker != nil {
		r.worker.InvalidateCredentials()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.binding {
		b.token = ""
		if r.role == "worker" {
			b.sessionApprovalID = ""
		}
	}
}

func (r *host) ProofHash(s model.Spec) (string, error) {
	if r.worker == nil {
		return "", ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	defer wr.mu.Unlock()
	b := wr.binding[s.Session]
	if b == nil || !b.proof.Verified || s.Task == "" || b.proof.Task != s.Task || b.proof.Claim != s.Claim || b.attachProof == "" {
		return "", ErrBinding
	}
	hash := sha256.Sum256([]byte(b.attachProof))
	return hex.EncodeToString(hash[:]), nil
}
