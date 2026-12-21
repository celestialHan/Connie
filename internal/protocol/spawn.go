package protocol

import (
	"crypto/sha256"
	"encoding/hex"
)

// SpawnApproval contains exactly the fields covered by a Worker launch approval.
type SpawnApproval struct {
	SpawnID   string
	SpaceID   string
	DaemonID  string
	Role      string
	CWD       string
	AgentType string
	Reason    string
	ExpiresAt int64
}

// ComputeBindingHash preserves the field order and millisecond timestamp of
// existing approvals, including when Server and Daemon upgrade separately.
func (a SpawnApproval) ComputeBindingHash() string {
	sum := sha256.Sum256(JSONBytes([]any{
		a.SpawnID, a.SpaceID, a.DaemonID, a.Role, a.CWD, a.AgentType, a.Reason, a.ExpiresAt,
	}))
	return hex.EncodeToString(sum[:])
}
