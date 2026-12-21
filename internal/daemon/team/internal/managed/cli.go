package managed

import (
	"crypto/subtle"
	"strings"

	"connie/internal/daemon/runtime"
	"connie/internal/identity"
	"connie/internal/ipc"
)

// The shell receives a local session key, never a Server or user credential.
func (r *host) shellEnvLocked(b *binding) []string {
	if b.proof.Space == "" {
		return nil
	}
	socketEnv, keyEnv := ipc.RouterSocketEnv, ipc.RouterKeyEnv
	var env []string
	if r.role == "worker" {
		socketEnv, keyEnv = ipc.WorkerSocketEnv, ipc.WorkerKeyEnv
	} else {
		env = append(env, "CONNIE_SPACE_ID="+b.proof.Space)
	}
	if r.agentSocket == "" {
		return env
	}
	b.shellKey = identity.ID()
	return append(env, socketEnv+"="+r.agentSocket, keyEnv+"="+b.shellKey)
}

// Called with the owning host locked. A key is usable only during an
// ordinary turn of this live session, never during an approval review.
func (r *host) shellBindingLocked(key string) *binding {
	if key == "" || r.closed {
		return nil
	}
	for _, b := range r.binding {
		if subtle.ConstantTimeCompare([]byte(b.shellKey), []byte(key)) != 1 {
			continue
		}
		if b.connection == nil || b.closed || b.retired || b.interrupting || b.approvalReview != "" ||
			!b.proof.Verified || !b.proof.Owned || b.proof.Space == "" || b.proof.Claim == "" ||
			(!b.active && !b.startingTurn) {
			return nil
		}
		select {
		case <-runtime.Local().WatchSessionExit(b.connection):
			return nil
		default:
			return b
		}
	}
	return nil
}

func (r *host) RouterShellBinding(key string) (Evidence, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.shellBindingLocked(key)
	if r.role != "router" || b == nil {
		return Evidence{}, false
	}
	proof := b.proof
	proof.InboxItem = b.inboxItem
	return proof, true
}

func (r *host) WorkerShellBinding(key string) (Evidence, string, bool) {
	wr := r.worker
	if wr == nil {
		return Evidence{}, "", false
	}
	wr.mu.Lock()
	defer wr.mu.Unlock()
	b := wr.shellBindingLocked(key)
	if b == nil || !b.workerReady || !b.active || b.proof.Turn == "" || b.proof.Worker == "" || b.token == "" {
		return Evidence{}, "", false
	}
	proof := b.proof
	proof.InboxItem = b.inboxItem
	return proof, b.token, true
}

// The terminal notification, not the CLI call, commits the task outcome.
func (r *host) QueueWorkerReport(key string, expected Evidence, summary string) error {
	wr := r.worker
	if wr == nil || expected.Task == "" || expected.Turn == "" || strings.TrimSpace(summary) == "" || len(summary) > 16000 {
		return ErrBinding
	}
	wr.mu.Lock()
	defer wr.mu.Unlock()
	b := wr.shellBindingLocked(key)
	if b == nil || !b.workerReady || !b.active || b.proof.Turn != expected.Turn || b.proof.Session != expected.Session ||
		b.proof.Claim != expected.Claim || b.proof.Task != expected.Task || b.summary != "" {
		return ErrBinding
	}
	b.summary = summary
	return nil
}
