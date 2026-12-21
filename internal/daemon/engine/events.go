package engine

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"connie/internal/daemon/model"
	"connie/internal/infra/slogx"
)

func (d *Engine) initEvents() {
	d.incoming = make(chan json.RawMessage, 16)
	d.resync = make(chan struct{}, 1)
	d.retry = make(chan struct{}, 1)
}

// Socket reads must never wait for SQLite, an HTTP scan or an Agent. If the
// bounded queue fills, the durable HTTP feed covers all dropped batches.
func (d *Engine) receiveEvents(raw json.RawMessage) {
	select {
	case d.incoming <- raw:
	default:
		d.Resync()
	}
}

func (d *Engine) Resync() {
	select {
	case d.resync <- struct{}{}:
	default:
	}
}

func (d *Engine) retryEvents() {
	select {
	case d.retry <- struct{}{}:
	default:
	}
}

// Only this loop advances the durable event cursor. With a connected
// push feed the timer only revisits deferred local deliveries.
func (d *Engine) runEvents(ctx context.Context, pushEnabled func() bool, ready func()) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var retry <-chan time.Time
	d.Resync()
	synchronized := false
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case raw := <-d.incoming:
			if !synchronized {
				continue
			}
			var batch model.EventBatch
			if json.Unmarshal(raw, &batch) == nil && d.Dispatcher.DispatchEvents(ctx, batch) == nil {
				continue
			}
			// Invalid ranges and failed commits re-enter through the durable cursor.
		case <-d.resync:
		case <-timer.C:
			if synchronized && pushEnabled() {
				if err := d.Dispatcher.RetryPendingEvents(ctx); err != nil {
					d.retryEvents()
				}
				timer.Reset(30 * time.Second)
				continue
			}
		case <-d.retry:
			if retry == nil {
				retry = time.After(time.Second)
			}
			continue
		case <-retry:
			retry = nil
		}
		// Supersede already queued frames with the following authenticated scan.
		// Do not drain frames arriving after the scan starts.
		for n := len(d.incoming); n > 0; n-- {
			<-d.incoming
		}
		err := d.Dispatcher.ReconcileEvents(ctx)
		synchronized = err == nil
		delay := 30 * time.Second
		if !pushEnabled() {
			delay = 2 * time.Second
		}
		if err == nil {
			ready()
		} else if ctx.Err() == nil {
			slogx.Emit(d.logger, slog.LevelWarn, "daemon", "daemon.sync_failed")
			delay = time.Second
		}
		timer.Reset(delay)
	}
}
