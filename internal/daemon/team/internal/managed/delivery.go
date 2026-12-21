package managed

import (
	"context"
	"errors"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
)

// ConfigureIdle installs the engine's nonblocking request to rescan durable events.
func (r *host) ConfigureIdle(wake func()) {
	r.onIdle = wake
	if r.worker != nil {
		r.worker.onIdle = wake
	}
}

// DeferReminder leaves mail in the inbox and arms one wakeup for this binding.
// Input checks admission again under the turn lock after any intervening I/O.
func (r *host) DeferReminder(spec model.Spec) bool {
	key := spec.Claim
	if key == "" {
		if r.worker != nil {
			return r.worker.DeferReminder(spec)
		}
		key = spec.Session
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[key]
	if b == nil || b.proof.Session != spec.Session || (!b.active && !b.startingTurn && b.reserved == "") {
		return false
	}
	b.reminderPending = true
	return true
}

func (r *host) turnEndedLocked(b *binding) {
	b.active, b.startingTurn = false, false
	r.wakeInboxLocked(b)
}

// Called under r.mu. A completed task still owns the session until Release.
func (r *host) wakeInboxLocked(b *binding) {
	if b.reminderPending && !b.active && !b.startingTurn && b.reserved == "" && r.onIdle != nil {
		b.reminderPending = false
		r.onIdle()
	}
}

// Destination keeps the verified binding with the input until the inbox
// commits its handoff record.
type Destination func(ctx context.Context, input runtime.Input) runtime.DeliveryResult

func BindDestination(host Host, spec model.Spec) Destination {
	return func(ctx context.Context, input runtime.Input) runtime.DeliveryResult {
		var proof model.Evidence
		var err error
		if input.Steer {
			proof, err = host.Steer(ctx, spec, input.Text)
		} else {
			proof, err = host.Input(ctx, spec, input.Text, input.Images...)
		}
		// A steer carries the active turn's original work ID, not the new message ID.
		switch {
		case errors.Is(err, ErrBusy):
			return runtime.DeliveryResult{Status: runtime.Deferred}
		case errors.Is(err, runtime.ErrRejected):
			return runtime.DeliveryResult{Status: runtime.Rejected}
		case err != nil || !proof.Verified || proof.Session != spec.Session ||
			spec.Claim != "" && proof.Claim != spec.Claim || !input.Steer && proof.Work != spec.Work:
			return runtime.DeliveryResult{Status: runtime.Unconfirmed}
		default:
			return runtime.DeliveryResult{Status: runtime.Delivered, Turn: proof.Turn}
		}
	}
}
