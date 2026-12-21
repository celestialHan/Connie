package outbox

import (
	"context"
	"log/slog"
	"time"

	"connie/internal/infra/slogx"
)

// Run each durable queue independently. A blocked receipt must not stall
// Router replies. The database owns deadlines, including across restarts.
type queue struct {
	Wake    <-chan struct{}
	Flush   func(ctx context.Context) error
	Next    func() (time.Time, error)
	Logger  *slog.Logger
	Failure string
}

func (q queue) run(ctx context.Context) {
	for ctx.Err() == nil {
		err := q.Flush(ctx)
		var next time.Time
		if err == nil {
			next, err = q.Next()
		}
		var retry <-chan time.Time
		if err != nil && ctx.Err() == nil {
			slogx.Emit(q.Logger, slog.LevelWarn, "daemon", q.Failure)
			retry = time.After(time.Second)
		} else if !next.IsZero() {
			// A startup flush may already own a ready record.
			retry = time.After(max(50*time.Millisecond, time.Until(next)))
		}
		select {
		case <-ctx.Done():
			return
		case <-q.Wake:
		case <-retry:
		}
	}
}
