// Package outbox delivers durable events, receipts and replies to the Server.
package outbox

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
)

// Service sends durable events and Router replies on independent queues.
type Service interface {
	// Configure the recipient before starting delivery.
	BindClaimAcknowledgements(notify func(ack ClaimAck))
	FlushClaim(ctx context.Context, claim string, seq int64) error

	CanAcceptReply(active int) bool
	RecordReply(reply model.RouterReply)

	RunDelivery(ctx context.Context)
	Close()
}

// ClaimAck is emitted only after the confirmation is committed locally.
type ClaimAck struct {
	Claim, Kind string
	Retried     bool
}

var ErrUnconfirmed = errors.New("claim event not acknowledged")

type service struct {
	*replyQueue
	events *sender
	logger *slog.Logger
}

func New(db *store.Store, client *auth.Client, logger *slog.Logger) Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &service{
		replyQueue: newReplyQueue(db, client),
		events:     &sender{Store: db, Client: client},
		logger:     logger,
	}
}

func (s *service) BindClaimAcknowledgements(notify func(ack ClaimAck)) {
	s.events.acknowledge = notify
}

func (s *service) FlushClaim(ctx context.Context, claim string, seq int64) error {
	return s.events.flushClaim(ctx, claim, seq)
}

// The engine opens both queues only after the authenticated snapshot.
func (s *service) RunDelivery(ctx context.Context) {
	events := queue{Wake: s.events.Store.Outgoing(), Flush: s.events.flush, Next: s.events.Store.NextEvent, Logger: s.logger, Failure: "daemon.outbox_failed"}
	replies := queue{Wake: s.replyQueue.wake, Flush: s.replyQueue.flush, Next: s.replyQueue.store.NextReply, Logger: s.logger, Failure: "daemon.router_reply_failed"}
	var jobs sync.WaitGroup
	jobs.Go(func() { events.run(ctx) })
	jobs.Go(func() { replies.run(ctx) })
	jobs.Wait()
}
