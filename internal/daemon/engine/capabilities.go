package engine

import (
	"context"
	"log/slog"
	"time"

	"connie/internal/daemon/runtime"
	"connie/internal/identity"
	"connie/internal/infra/slogx"
)

// Capability registration belongs to the engine's server connection. Probe
// again on every retry so a change during registration is never lost.
type discovery struct {
	probe   func() runtime.Capabilities
	mode    string
	logger  *slog.Logger
	changes chan struct{}
	publish func(ctx context.Context, id string, body object) error
}

func newDiscovery(probe func() runtime.Capabilities, mode string, logger *slog.Logger, publish func(ctx context.Context, id string, body object) error) *discovery {
	return &discovery{probe: probe, mode: mode, logger: logger, changes: make(chan struct{}, 1), publish: publish}
}

// One signal covers all changes during a request, including initial registration.
func (d *discovery) changed() {
	select {
	case d.changes <- struct{}{}:
	default:
	}
}

func (d *discovery) run(ctx context.Context, watch func(ctx context.Context, changed func())) {
	done := make(chan struct{})
	go func() { defer close(done); watch(ctx, d.changed) }()
	defer func() { <-done }()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.changes:
			if !d.register(ctx) {
				return
			}
		}
	}
}

func (d *discovery) register(ctx context.Context) bool {
	delay := time.Second
	for ctx.Err() == nil {
		if err := d.reportCapabilities(ctx); err == nil {
			return true
		}
		slogx.Emit(d.logger, slog.LevelWarn, "daemon", "daemon.capabilities_failed")
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
			delay = min(2*delay, 30*time.Second)
		}
	}
	return false
}

func (d *discovery) reportCapabilities(ctx context.Context) error {
	c := d.probe()
	caps := map[string]any{"ws_wakeup": true, "http_fallback": true, "resume": c.Resume,
		"orphan_reconcile": c.Resume || c.Exclusive, "visible_spawn": c.Visible, "background_spawn": c.BackgroundSpawn,
		"bind_existing":   c.BindExisting,
		"steer_supported": c.Steer, "exclusive_turn": c.Exclusive, "input_busy": c.InputBusy,
		"tools": runtime.Local().ListControlledAgentTypes(), "host_mode": d.mode}
	return d.publish(ctx, identity.ID(), map[string]any{"capabilities": caps})
}
