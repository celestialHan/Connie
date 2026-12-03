package host

import (
	"context"
	"errors"

	"connie/internal/local/agentadapter"
)

// RecoverInterruptedWorker only records the outcome of the previously started
// turn. Reading a rollout never opens the session or executes another turn.
func (r *Runtime) RecoverInterruptedWorker(ctx context.Context, s Spec, thread, turn string) (Evidence, error) {
	if r.worker == nil || r.store == nil || !r.WithinWorkspace(s.CWD) ||
		s.Task == "" || s.Claim == "" || s.Space == "" || s.Session == "" || s.Launch == "" {
		return Evidence{}, ErrUnavailable
	}
	if !agentadapter.InterruptedCodexTurn(ctx, r.worker.home, s.CWD, thread, turn) {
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
