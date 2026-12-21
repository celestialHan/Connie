package managed

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"connie/internal/daemon/model"
	"connie/internal/identity"
)

var ErrOwnerRequired = errors.New("verified workbench owner required")

const routerCommandApprovalTimeout = 2 * time.Minute
const workerApprovalReviewTimeout = 20 * time.Second

type WorkerApprovalRequest func(ctx context.Context, proof Evidence, id string, notifyRouter bool) error

func (r *host) ConfigureWorkerApproval(request WorkerApprovalRequest) {
	r.workerApprovalRequest = request
	if r.worker != nil {
		r.worker.workerApprovalRequest = request
	}
}

type CommandApproval struct {
	ID        string `json:"id"`
	Command   string `json:"command"`
	CWD       string `json:"cwd"`
	ExpiresAt int64  `json:"expires_at"`
	Worker    string `json:"worker_id,omitempty"`
	Task      string `json:"task_id,omitempty"`
}

type pendingCommandApproval struct {
	CommandApproval
	reviewUntil time.Time
	ctx         context.Context
	cancel      context.CancelFunc
	answer      chan bool
	decided     bool
}

type ApprovalStatus struct {
	RouterIssue            string                  `json:"router_issue,omitempty"`
	WorkerIssue            string                  `json:"worker_issue,omitempty"`
	Pending                *CommandApproval        `json:"pending"`
	SessionApprovalID      string                  `json:"session_approval_id,omitempty"`
	WorkerPending          []CommandApproval       `json:"worker_pending,omitempty"`
	WorkerSessionApprovals []WorkerSessionApproval `json:"worker_session_approvals,omitempty"`
}

type WorkerSessionApproval struct {
	ID     string `json:"id"`
	Worker string `json:"worker_id"`
}

func (r *host) localApprovalOrigin() bool {
	addr, err := url.Parse(r.serverOrigin)
	return err == nil && addr.Scheme == "http" && addr.Port() != "" &&
		(addr.Hostname() == "127.0.0.1" || addr.Hostname() == "localhost" || addr.Hostname() == "::1")
}

func (r *host) routerApprovalAvailable() bool {
	return r.role == "router" && r.mode == "real" && r.localApprovalOrigin() && r.approvalPolicy(true) == "on-request"
}

func (r *host) workerApprovalAvailable() bool {
	return r.role == "worker" && r.mode == "real" && r.workerApprovalRequest != nil && r.localApprovalOrigin()
}

func (r *host) commandApproval(ctx context.Context, b *binding, raw json.RawMessage) map[string]string {
	decision := map[string]string{"decision": "decline"}
	var call struct {
		ThreadID, TurnID, ItemID, Command, CWD string
		NetworkApprovalContext                 *json.RawMessage
		AdditionalPermissions                  *json.RawMessage
	}
	worker := r.workerApprovalAvailable()
	if (!worker && !r.routerApprovalAvailable()) || json.Unmarshal(raw, &call) != nil ||
		!identity.ValidID(call.TurnID) || !identity.ValidID(call.ItemID) ||
		strings.TrimSpace(call.Command) == "" || len(call.Command) > 8000 ||
		!filepath.IsAbs(call.CWD) || len(call.CWD) > 1024 ||
		call.NetworkApprovalContext != nil || call.AdditionalPermissions != nil {
		return decision
	}
	ctx, cancel := context.WithTimeout(ctx, routerCommandApprovalTimeout)
	defer cancel()
	r.mu.Lock()
	if !r.commandApprovalBinding(b, worker) || b.interrupting || b.approvalReview != "" ||
		(!b.active && !b.startingTurn) || call.ThreadID != b.proof.Thread ||
		(b.proof.Turn != "" && b.proof.Turn != call.TurnID) || b.token == "" || ctx.Err() != nil {
		r.mu.Unlock()
		return decision
	}
	b.proof.Turn = call.TurnID
	if b.commandApproval != nil {
		r.mu.Unlock()
		return decision
	}
	if grant := b.sessionApprovalID; grant != "" {
		proof := b.proof
		r.mu.Unlock()
		if !worker || r.checkWorkerSessionApproval(ctx, b, proof, grant) {
			decision["decision"] = "accept"
		}
		return decision
	}
	deadline, _ := ctx.Deadline()
	request := &pendingCommandApproval{
		CommandApproval: CommandApproval{ID: identity.ID(), Command: call.Command, CWD: call.CWD, ExpiresAt: deadline.UnixMilli()},
		ctx:             ctx, cancel: cancel, answer: make(chan bool, 1),
	}
	proof := b.proof
	if worker {
		request.Worker, request.Task = proof.Worker, proof.Task
		request.reviewUntil = time.Now().Add(workerApprovalReviewTimeout)
	}
	b.commandApproval = request
	r.mu.Unlock()

	if worker {
		notifyCtx, cancelNotice := context.WithTimeout(ctx, 3*time.Second)
		err := r.workerApprovalRequest(notifyCtx, proof, request.ID, true)
		cancelNotice()
		if err != nil {
			r.mu.Lock()
			if errors.Is(err, ErrBinding) {
				b.commandApproval = nil
				r.mu.Unlock()
				return decision
			}
			request.reviewUntil = time.Time{}
			r.mu.Unlock()
		}
	}
	var approved bool
	select {
	case <-ctx.Done():
	case approved = <-request.answer:
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	b.commandApproval = nil
	if approved && ctx.Err() == nil && r.commandApprovalBinding(b, worker) && !b.interrupting &&
		(b.active || b.startingTurn) && b.proof.Turn == call.TurnID {
		decision["decision"] = "accept"
	}
	return decision
}

func (r *host) checkWorkerSessionApproval(ctx context.Context, b *binding, proof Evidence, grant string) bool {
	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if r.workerApprovalRequest(checkCtx, proof, identity.ID(), false) != nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return checkCtx.Err() == nil && b.sessionApprovalID == grant && r.commandApprovalBinding(b, true) &&
		!b.interrupting && (b.active || b.startingTurn) && b.token != "" &&
		b.proof.Claim == proof.Claim && b.proof.Turn == proof.Turn
}

func (r *host) commandApprovalBinding(b *binding, worker bool) bool {
	if worker {
		return b.workspace != "" && b.proof.Space != "" && b.proof.Worker != "" && b.proof.Task != "" &&
			b.proof.Owned && b.proof.Verified && !b.closed && b.reserved == b.proof.Task &&
			r.binding[b.proof.Claim] == b
	}
	return r.routerApprovalBinding(b.proof.Space) == b
}

// routerApprovalBinding is called with the host lock held. The grant belongs
// to this live binding, so a replaced or resumed binding starts without one.
func (r *host) routerApprovalBinding(space string) *binding {
	var selected *binding
	for _, b := range r.binding {
		if b.proof.Space == space && b.proof.Verified && !b.closed && !b.retired {
			if selected != nil && selected != b {
				return nil
			}
			selected = b
		}
	}
	return selected
}

func (b *binding) pendingCommand() *pendingCommandApproval {
	req := b.commandApproval
	if req == nil || req.decided || req.ctx.Err() != nil {
		return nil
	}
	deadline, _ := req.ctx.Deadline()
	if !time.Now().Before(deadline) {
		return nil
	}
	return req
}

func (r *host) RouterApprovalStatus(space string) ApprovalStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	status := ApprovalStatus{}
	if c := r.Probe(); !c.Resume {
		status.RouterIssue = c.Reason
	}
	if r.worker != nil {
		if c := r.worker.Probe(); !c.Resume {
			status.WorkerIssue = c.Reason
		}
	}
	if r.recovery[space] && status.RouterIssue == "" {
		status.RouterIssue = "resume_failed"
	}
	if b := r.routerApprovalBinding(space); b != nil {
		status.SessionApprovalID = b.sessionApprovalID
		if pending := b.pendingCommand(); pending != nil {
			approval := pending.CommandApproval
			status.Pending = &approval
		}
	}
	if r.worker != nil {
		worker := r.worker
		worker.mu.Lock()
		defer worker.mu.Unlock()
		if worker.recovery[space] && status.WorkerIssue == "" {
			status.WorkerIssue = "resume_failed"
		}
		for key, b := range worker.binding {
			if key == b.proof.Session && b.hasWorkerSessionApproval(space) {
				status.WorkerSessionApprovals = append(status.WorkerSessionApprovals,
					WorkerSessionApproval{ID: b.sessionApprovalID, Worker: b.proof.Worker})
			}
			if key != b.proof.Claim || b.proof.Space != space || b.interrupting ||
				b.token == "" || !worker.commandApprovalBinding(b, true) {
				continue
			}
			if req := b.pendingCommand(); req != nil && !req.awaitingRouterReview() {
				status.WorkerPending = append(status.WorkerPending, req.CommandApproval)
			}
		}
		slices.SortFunc(status.WorkerPending, func(a, b CommandApproval) int {
			if byExpiry := cmp.Compare(a.ExpiresAt, b.ExpiresAt); byExpiry != 0 {
				return byExpiry
			}
			return strings.Compare(a.ID, b.ID)
		})
		slices.SortFunc(status.WorkerSessionApprovals, func(a, b WorkerSessionApproval) int {
			return strings.Compare(a.Worker, b.Worker)
		})
	}
	return status
}

// DecideCommand applies a workbench decision to the current pending operation.
// Rejecting a command or revoking a grant never increases authority.
func (r *host) DecideCommand(space, id, action string, ownerVerified bool) (string, error) {
	if !ownerVerified && action != "reject" && action != "revoke_session" {
		return "", ErrOwnerRequired
	}
	return r.resolveRouterApproval(space, id, action)
}

func (r *host) resolveRouterApproval(space, id, action string) (string, error) {
	if r.routerApprovalAvailable() {
		state, err := r.resolveOwnApproval(space, id, action)
		if err == nil {
			return state, nil
		}
	}
	return r.resolveWorkerApproval(space, id, action, false)
}

func (r *host) resolveOwnApproval(space, id, action string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.routerApprovalBinding(space)
	if b == nil {
		return "", ErrBinding
	}
	if action == "revoke_session" {
		if b.sessionApprovalID != id || id == "" {
			return "", ErrBinding
		}
		b.sessionApprovalID = ""
		return "session_revoked", nil
	}
	req := b.pendingCommand()
	if req == nil || req.ID != id || b.token == "" {
		return "", ErrBinding
	}
	var state string
	switch action {
	case "reject":
		state = "rejected"
	case "approve":
		state = "approved"
	case "approve_session":
		b.sessionApprovalID = req.ID
		state = "session_approved"
	default:
		return "", ErrBinding
	}
	req.decided = true
	req.answer <- action != "reject"
	return state, nil
}

func (req *pendingCommandApproval) awaitingRouterReview() bool {
	return time.Now().Before(req.reviewUntil)
}

func (b *binding) hasWorkerSessionApproval(space string) bool {
	return b.proof.Space == space && b.proof.Worker != "" && b.proof.Verified && b.proof.Owned &&
		!b.closed && !b.retired && b.sessionApprovalID != ""
}

// Keep the grant only while the same membership owns this live session.
func (b *binding) preserveWorkerSessionApproval(spec model.Spec) {
	if spec.Space != b.proof.Space || spec.Worker != b.proof.Worker || spec.MemberEpoch != b.proof.MemberEpoch {
		b.sessionApprovalID = ""
	}
}

// workerApproval is looked up by the original local pending request and space.
func (r *host) workerApproval(space, id string) (*binding, *pendingCommandApproval) {
	for key, b := range r.binding {
		if key == b.proof.Claim && b.proof.Space == space && r.commandApprovalBinding(b, true) &&
			!b.interrupting && b.token != "" {
			if req := b.pendingCommand(); req != nil && req.ID == id {
				return b, req
			}
		}
	}
	return nil, nil
}

func (r *host) WorkerApprovalForReview(space, id string) (CommandApproval, bool) {
	worker := r.worker
	if worker == nil {
		return CommandApproval{}, false
	}
	worker.mu.Lock()
	defer worker.mu.Unlock()
	_, req := worker.workerApproval(space, id)
	if req == nil || !req.awaitingRouterReview() {
		return CommandApproval{}, false
	}
	return req.CommandApproval, true
}

func (r *host) resolveWorkerApproval(space, id, action string, routerReview bool) (string, error) {
	worker := r.worker
	if worker == nil {
		return "", ErrBinding
	}
	worker.mu.Lock()
	defer worker.mu.Unlock()
	if action == "revoke_session" && !routerReview && id != "" {
		for key, b := range worker.binding {
			if key == b.proof.Session && b.hasWorkerSessionApproval(space) && b.sessionApprovalID == id {
				b.sessionApprovalID = ""
				return "session_revoked", nil
			}
		}
		return "", ErrBinding
	}
	b, req := worker.workerApproval(space, id)
	if req == nil || req.awaitingRouterReview() != routerReview {
		return "", ErrBinding
	}
	switch action {
	case "forward":
		if routerReview {
			req.reviewUntil = time.Time{}
			return "forwarded", nil
		}
	case "reject":
		req.decided = true
		req.answer <- false
		return "rejected", nil
	case "approve", "approve_session":
		if !routerReview {
			state := "approved"
			if action == "approve_session" {
				b.sessionApprovalID = req.ID
				state = "session_approved"
			}
			req.decided = true
			req.answer <- true
			return state, nil
		}
	}
	return "", ErrBinding
}
