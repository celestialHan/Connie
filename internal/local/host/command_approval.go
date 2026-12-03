package host

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"connie/internal/local/identity"
)

func (r *Runtime) commandApproval(ctx context.Context, b *binding, raw json.RawMessage) map[string]string {
	decision := map[string]string{"decision": "decline"}
	var call struct {
		ThreadID, TurnID, ItemID, Command, CWD string
		NetworkApprovalContext                 *json.RawMessage
		AdditionalPermissions                  *json.RawMessage
	}
	if r.approvalPolicy() != "on-request" || r.tools == nil || json.Unmarshal(raw, &call) != nil ||
		!nativeID.MatchString(call.TurnID) || !nativeID.MatchString(call.ItemID) ||
		strings.TrimSpace(call.Command) == "" || len(call.Command) > 8000 ||
		!filepath.IsAbs(call.CWD) || len(call.CWD) > 1024 ||
		call.NetworkApprovalContext != nil || call.AdditionalPermissions != nil {
		return decision
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	r.mu.Lock()
	if b.closed || b.interrupting || (!b.active && !b.startingTurn) || call.ThreadID != b.proof.Thread ||
		(b.proof.Turn != "" && b.proof.Turn != call.TurnID) || b.token == "" {
		r.mu.Unlock()
		return decision
	}
	b.proof.Turn = call.TurnID
	b.cancelCommandApproval = cancel
	proof, token := b.proof, b.token
	r.mu.Unlock()

	result, err := r.tools(ctx, proof, token, identity.ID(), "command_approval",
		map[string]string{"command": call.Command, "cwd": call.CWD})

	r.mu.Lock()
	defer r.mu.Unlock()
	b.cancelCommandApproval = nil
	if approved, _ := result.(bool); err == nil && ctx.Err() == nil && approved && !b.closed && !b.interrupting &&
		(b.active || b.startingTurn) && b.proof.Turn == call.TurnID {
		decision["decision"] = "accept"
	}
	return decision
}
