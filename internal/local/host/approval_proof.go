package host

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"connie/internal/local/identity"
	"github.com/go-webauthn/webauthn/protocol"
)

// DecideCommand is the only external transition into a positive native decision.
// Rejecting a request and revoking an existing grant never increase authority.
func (r *Runtime) DecideCommand(keys *identity.ApprovalKeys, op identity.Operation, proof *identity.Proof) (string, *protocol.CredentialAssertion, error) {
	switch op.Action {
	case "approve", "approve_session":
		binding := r.approvalBinding(op.Space, op.ID)
		if binding == "" {
			return "", nil, ErrBinding
		}
		op.Binding = binding
		if keys == nil || op.Request == "" {
			return "", nil, identity.ErrInvalidProof
		}
		options, err := keys.Verify(op, proof)
		if options != nil || err != nil {
			return "", options, err
		}
	case "reject", "revoke_session":
	default:
		return "", nil, ErrBinding
	}
	// Resolve against the original pending ID under the runtime lock. Cancellation,
	// expiry, binding replacement or another decision while verifying all fail closed.
	state, err := r.resolveRouterApproval(op.Space, op.ID, op.Action)
	return state, nil, err
}

func (r *Runtime) approvalBinding(space, id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.routerApprovalAvailable() {
		if b := r.routerApprovalBinding(space); b != nil {
			if req := b.pendingCommand(); req != nil && req.ID == id {
				return commandDigest(b, req)
			}
		}
	}
	if r.worker != nil {
		r.worker.mu.Lock()
		defer r.worker.mu.Unlock()
		b, req := r.worker.workerApproval(space, id)
		if req != nil && !req.awaitingRouterReview() {
			return commandDigest(b, req)
		}
	}
	return ""
}

func commandDigest(b *binding, req *pendingCommandApproval) string {
	p := b.proof
	raw, _ := json.Marshal([]any{req.CommandApproval, p.Session, p.Claim, p.Thread, p.Turn, p.MemberEpoch})
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}
