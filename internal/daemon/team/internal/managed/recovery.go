package managed

import (
	"context"
	"errors"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
)

// RecoverInterruptedWorker only records the outcome of the previously started
// turn. Reading a rollout never opens the session or executes another turn.
func (r *host) RecoverInterruptedWorker(ctx context.Context, s model.Spec, thread, turn string) (Evidence, error) {
	if r.worker == nil || r.store == nil || !r.WithinWorkspace(s.CWD) ||
		s.Task == "" || s.Claim == "" || s.Space == "" || s.Session == "" || s.Launch == "" {
		return Evidence{}, ErrUnavailable
	}
	if !runtime.Local().CheckInterruptedTurn(ctx, r.worker.home, s.CWD, thread, turn) {
		return Evidence{}, ErrUnavailable
	}
	worker := r.worker
	worker.mu.Lock()
	defer worker.mu.Unlock()
	if proof, err := r.store.Load(s.Claim); !errors.Is(err, ErrUnavailable) {
		return proof, err
	}
	if b := worker.binding[s.Claim]; b != nil {
		if b.proof.Thread != thread || b.proof.Turn != turn || b.proof.Session != s.Session ||
			b.proof.Task != s.Task || b.proof.Claim != s.Claim || b.proof.Launch != s.Launch ||
			b.proof.Space != s.Space || b.proof.CWD != s.CWD || b.startingTurn {
			return Evidence{}, ErrBinding
		}
		if b.active {
			worker.complete(b, "cancelled")
			return r.store.Load(s.Claim)
		}
	}
	proof := Evidence{Spec: s, Thread: thread, Turn: turn, State: "cancelled", Source: "codex_rollout", Verified: true, Owned: true}
	if err := r.store.Save(proof); err != nil {
		return Evidence{}, err
	}
	return proof, nil
}

// Retry the original terminal write while its binding still exists. A failed
// write must never make an uncommitted result visible to settlement.
func (r *host) retryTerminalProof(s model.Spec) (Evidence, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[s.Claim]
	if b == nil || b.pendingProof == nil || r.store == nil {
		return Evidence{}, false, nil
	}
	proof := *b.pendingProof
	if b.closed || proof.Turn == "" || proof.Turn != b.proof.Turn || proof.Claim != s.Claim ||
		proof.Task != s.Task || proof.Session != s.Session || !proof.Verified || !proof.Owned {
		return Evidence{}, true, ErrBinding
	}
	if err := r.store.Save(proof); err != nil {
		return Evidence{}, true, err
	}
	b.proof, b.pendingProof = proof, nil
	return proof, true, nil
}
