// Package dispatcher routes verified Daemon requests to their owning services.
// Each entry point accepts only the operations available to its caller.
package dispatcher

import (
	"context"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/inbox"
	"connie/internal/daemon/model"
	"connie/internal/daemon/team"
)

type object = map[string]any

type Dispatcher struct {
	Team   team.Service
	Client *auth.Client
	Host   team.Host
	Device team.DeviceControl
	Mode   string

	Local   LocalControl
	Inbox   inbox.Service
	Changed func()
	Resync  func()
}

func (d *Dispatcher) DispatchEvents(ctx context.Context, batch model.EventBatch) error {
	return d.Inbox.ReceiveEvents(ctx, batch)
}

func (d *Dispatcher) ReconcileEvents(ctx context.Context) error {
	return d.Inbox.SyncEvents(ctx)
}

func (d *Dispatcher) RetryPendingEvents(ctx context.Context) error {
	return d.Inbox.RetryPendingEvents(ctx)
}
