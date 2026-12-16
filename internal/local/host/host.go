// Package host owns the boundary between Connie claims and native Codex evidence.
package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"connie/internal/local/agentadapter"
	"connie/internal/local/identity"
	"connie/internal/pkg/privatefs"
)

var ErrUnavailable = errors.New("host capability unavailable")

var ErrBinding = errors.New("host binding mismatch")

type Capabilities struct {
	APIKeyConfigured bool   `json:"api_key_configured,omitempty"`
	CLI              bool   `json:"cli_available"`
	Authenticated    bool   `json:"authenticated"`
	State            string `json:"state"`
	Reason           string `json:"reason,omitempty"`
	Backend          string `json:"backend"`
	Version          string `json:"version,omitempty"`
	Resume           bool   `json:"resume"`
	BackgroundSpawn  bool   `json:"background_spawn"`
	BindExisting     bool   `json:"bind_existing"`
	InputBusy        bool   `json:"input_busy"`
	Visible          bool   `json:"visible_spawn"`
	Exclusive        bool   `json:"exclusive_turn"`
	Steer            bool   `json:"steer_supported"`
}

type Spec struct {
	WorkerRole string          `json:"worker_role,omitempty"`
	Credential string          `json:"-"`
	Space      string          `json:"space_id,omitempty"`
	Scope      json.RawMessage `json:"scope,omitempty"`
	Claim      string          `json:"claim_id"`
	Session    string          `json:"session_id"`
	Task       string          `json:"task_id,omitempty"`
	Work       string          `json:"work_id,omitempty"`
	Launch     string          `json:"launch_id,omitempty"`
	CWD        string          `json:"cwd,omitempty"`
	Text       string          `json:"-"`

	ReplyMessageID string `json:"-"`
	InboxItem      string `json:"-"`
	InboxOffset    int    `json:"-"`
	ApprovalReview string `json:"-"`
	Worker         string `json:"-"`
	MemberEpoch    int64  `json:"-"`
	ApprovedSpawn  bool   `json:"-"`
}

type Evidence struct {
	Summary     string `json:"summary,omitempty"`
	SessionName string `json:"-"`
	Spec
	Thread       string `json:"thread_id,omitempty"`
	Turn         string `json:"turn_id,omitempty"`
	Source       string `json:"source"`
	State        string `json:"state"`
	Verified     bool   `json:"verified"`
	Owned        bool   `json:"owned"`
	Visible      bool   `json:"visible,omitempty"`
	Intervenable bool   `json:"intervenable,omitempty"`
}

type Image struct {
	MediaType string
	Bytes     []byte
}

type Host interface {
	Probe() Capabilities
	StartRouter(ctx context.Context, spec Spec) (Evidence, error)
	Launch(ctx context.Context, spec Spec) (Evidence, error)
	Inspect(ctx context.Context, claim string) (Evidence, error)
	Reserve(ctx context.Context, spec Spec) error
	Start(ctx context.Context, spec Spec) (Evidence, error)
	Input(ctx context.Context, spec Spec, text string, images ...Image) (Evidence, error)
	Steer(ctx context.Context, spec Spec, text string) (Evidence, error)
	Interrupt(ctx context.Context, spec Spec, expectedTurn string) error
	Reconcile(ctx context.Context, spec Spec) (Evidence, error)
	Refresh(ctx context.Context, spec Spec, token string) error
	Close()
}

type Runtime struct {
	role, serverOrigin, exeDir string
	routerReplies              RouterReplyRecorder
	pendingRouterReplies       []pendingRouterReply
	workerApprovalRequest      WorkerApprovalRequest
	routerSocket               string

	bootstrap         func(ctx context.Context, session, goal string) error
	workspace         string
	worker            *Runtime
	tools             ToolHandler
	store             Facts
	ctx               context.Context
	mode              string
	caps              Capabilities
	capsMu            sync.RWMutex
	loginMu           sync.Mutex
	profileMu         sync.Mutex
	recovery          map[string]bool
	home, cwd, binary string
	binaryInfo        os.FileInfo
	mu                sync.Mutex
	closed            bool
	binding           map[string]*binding
}

type binding struct {
	pendingRole                  string
	imageDir                     string
	replyMessageID, replyItemID  string
	replyBuf                     strings.Builder
	replyCapped, replyCommentary bool
	workerFinal, workerFinalTurn string
	inboxItem                    string
	inboxOffset                  int

	commandApproval   *pendingCommandApproval
	sessionApprovalID string
	routerSessionKey  string
	approvalReview    string
	reviewDecision    string
	reviewTurn        string

	closed        bool
	retired       bool
	interrupting  bool
	deadline      *time.Timer
	attachProof   string
	workspace     string
	terminal      *terminalSession
	reserved      string
	delegate      bool
	active        bool
	startingTurn  bool
	terminalTurn  string
	terminalState string
	summary       string
	proof         Evidence
	rpc           agentadapter.Session
	token         string
}

func (r *Runtime) Probe() Capabilities {
	r.capsMu.RLock()
	defer r.capsMu.RUnlock()
	return r.caps
}

func (r *Runtime) StartRouter(ctx context.Context, s Spec) (Evidence, error) {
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
		if s.CWD != r.cwd || !nativeID.MatchString(s.Session) || privatefs.CheckDirectory(r.cwd) != nil {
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
	if r.Probe().Backend == "exec" {
		return r.execTurn(ctx, b, "Read the Connie project name and coordinate the requested work.")
	}
	proof, err := r.openBinding(ctx, b, s.CWD, "router", nil)
	if err != nil {
		r.closeBinding(b)
	}
	return proof, err
}

// ResumeRouter rebinds an existing native thread in the Router workspace.
func (r *Runtime) ResumeRouter(ctx context.Context, s Spec, thread string) (proof Evidence, err error) {
	if r != nil && s.Space != "" {
		defer func() { r.recordRecovery(s.Space, err == nil) }()
	}

	if r.mode != "real" || r.role != "router" || r.Probe().Backend != "app-server" || !r.Probe().Resume {
		return Evidence{}, ErrUnavailable
	}
	if !nativeID.MatchString(s.Session) || s.Claim == "" || s.Space == "" || s.Credential == "" ||
		thread != "" && !nativeID.MatchString(thread) {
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
	proof, err = r.openBinding(ctx, b, cwd, "router", &thread)
	if err != nil {
		r.closeBinding(b)
	}
	return proof, err
}

func (r *Runtime) Inspect(ctx context.Context, claim string) (Evidence, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[claim]
	if b == nil || !b.proof.Verified {
		if r.worker != nil {
			return r.worker.Inspect(ctx, claim)
		}
		return Evidence{}, ErrUnavailable
	}
	if b.rpc != nil {
		select {
		case <-b.rpc.Done():
			return Evidence{}, ErrUnavailable
		default:
		}
	}
	return b.proof, nil
}

func (r *Runtime) Input(ctx context.Context, s Spec, text string, images ...Image) (Evidence, error) {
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
	if r.mode == "mock" {
		proof := b.proof
		r.mu.Unlock()
		proof.Work, proof.State = s.Work, "delivered"
		return proof, nil
	}
	if r.role == "worker" && (!b.delegate || b.reserved != "") {
		r.mu.Unlock()
		return Evidence{}, ErrBusy
	}
	r.mu.Unlock()
	var proof Evidence
	var err error
	if r.Probe().Backend == "exec" {
		proof, err = r.execTurn(ctx, b, text, images...)
	} else {
		proof, err = r.startTurn(ctx, b, text, s, images...)
	}
	if err != nil {
		return Evidence{}, err
	}
	proof.Work, proof.State = s.Work, "delivered"
	return proof, nil
}

func (r *Runtime) turn(s Spec) (agentadapter.Session, Evidence, error) {
	if r.worker != nil && (s.Task != "" || s.Claim == "") {
		if s.Claim == "" {
			s.Claim = s.Session
		}
		return r.worker.turn(s)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[s.Claim]
	if b == nil || b.rpc == nil || s.Session != b.proof.Session || s.Task != b.proof.Task || b.proof.Turn == "" || !b.active {
		return nil, Evidence{}, ErrBinding
	}
	if s.InboxItem != "" {
		b.inboxItem, b.inboxOffset = s.InboxItem, 0
	}
	return b.rpc, b.proof, nil
}

func (r *Runtime) Steer(ctx context.Context, s Spec, text string) (Evidence, error) {
	rpc, proof, err := r.turn(s)
	if err != nil {
		return Evidence{}, err
	}
	turn, err := rpc.SteerTurn(ctx, proof.Thread, proof.Turn, text)
	if err != nil {
		return Evidence{}, err
	}
	if turn != proof.Turn {
		return Evidence{}, ErrBinding
	}
	return proof, nil
}

func (r *Runtime) Interrupt(ctx context.Context, s Spec, expectedTurn string) error {
	rpc, proof, err := r.turn(s)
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
	return rpc.InterruptTurn(ctx, proof.Thread, proof.Turn)
}

func (r *Runtime) Reconcile(ctx context.Context, s Spec) (Evidence, error) {
	if s.Task != "" && r.store != nil {
		proof, err := r.store.Load(s.Claim)
		if err == nil && proof.Verified && proof.Owned && proof.Task == s.Task && proof.Session == s.Session {
			return proof, nil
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

func (r *Runtime) Refresh(ctx context.Context, s Spec, token string) error {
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

func (r *Runtime) Close() {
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
func (r *Runtime) RetireRouter(s Spec) {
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
func (r *Runtime) InvalidateCredentials() {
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

func (r *Runtime) ProofHash(s Spec) (string, error) {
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
