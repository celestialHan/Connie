// Package inbox persists project events and delivers messages to Agent sessions.
package inbox

import (
	"context"
	"log/slog"
	"sync"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
)

type object = map[string]any

// Service owns the inbound cursor. The engine serializes push, sync and retry.
// Only a complete sync can supply Team with an inventory of active claims.
type Service interface {
	// ReceiveEvents commits a live batch before handing it to Team.
	ReceiveEvents(ctx context.Context, batch model.EventBatch) error
	// SyncEvents catches up from the durable cursor over HTTP.
	SyncEvents(ctx context.Context) error
	// RetryPendingEvents revisits local deliveries without advancing the cursor.
	RetryPendingEvents(ctx context.Context) error

	// The WebSocket handshake resumes at the last committed cursor.
	GetCheckpoint() (int64, error)
	// Stop admitting new Team work before waiting for reminder delivery.
	WaitForDeliveries()
}

type Config struct {
	Client  *auth.Client
	Store   *store.Store
	Runtime runtime.Service
	Logger  *slog.Logger

	ObserveEpoch      func(epoch string)
	HandleInboxEvents func(ctx context.Context, events team.Events) error
	Retry             func()
}

func New(cfg Config) Service {
	return &service{Config: cfg}
}

type service struct {
	Config
	discovering sync.Map // one pending discovery per membership
	deliveries  sync.WaitGroup
}
