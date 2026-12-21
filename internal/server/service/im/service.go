package im

import (
	"context"
	"time"

	"connie/internal/server/dal"
	"connie/internal/server/model"
)

type Service interface {
	App(id string) (model.FeishuApp, bool)
	Verify(ctx context.Context, appID string, app model.FeishuApp, headers Signature, raw []byte, trace func(delivery model.FeishuDelivery) context.Context) (model.FeishuDelivery, error)
}

type Config struct {
	Apps          map[string]model.FeishuApp
	Confirmations model.FeishuConfirmationResolver
	Registered    func(executor, agent string) bool
}

func New(cfg Config, now func() time.Time, transact func(ctx context.Context, apply func(tx *dal.Transaction) error) error) (Service, error) {
	apps, err := copyApps(cfg.Apps)
	if err != nil {
		return nil, err
	}
	cfg.Apps = apps
	return verifier{Config: cfg, Now: now, Transact: transact}, nil
}

type Projects interface {
	UpdateSettings(tx *dal.Transaction, input *model.CollabInput) (model.Object, error)
	GetSettings(tx *dal.Transaction, input *model.CollabInput) (model.Object, error)
	Bindings(ctx context.Context, store *dal.Store, channel string) ([]model.IMBinding, error)
	AuthorizeBinding(tx *dal.Transaction, b model.IMBinding) (space, binding model.Object, err error)
	MessageMatchesBinding(body, binding model.Object) bool
}

func NewProjects(providers []model.IMProvider) Projects { return append(projects(nil), providers...) }

// Journal scopes delivery state and retries to one Feishu binding.
type Journal interface {
	ForBinding(binding string) Journal
	QueueReplies(ctx context.Context, cursor int64, events []model.IMEvent) error
	Accept(ctx context.Context, id string, data []byte, now time.Time) (bool, error)
	Cursor(ctx context.Context) (int64, error)
	Close() error
	FindMessage(ctx context.Context, id string) (model.FeishuEntry, error)
	StopDelivery(ctx context.Context, id, reason string) error
	HasPendingSubmission(ctx context.Context) (bool, error)
	PendingSubmissions(ctx context.Context) ([]model.FeishuEntry, error)
	PendingReplies(ctx context.Context, now int64) ([]model.FeishuEntry, error)
	PendingReactions(ctx context.Context, now, ago int64, disabled bool) ([]model.FeishuEntry, error)
	SaveRequest(ctx context.Context, id string, data []byte) error
	RetryDelivery(ctx context.Context, id string, at int64) error
	MarkSubmitted(ctx context.Context, id string, messageID string) error
	MarkSending(ctx context.Context, id string, at int64) error
	MarkSent(ctx context.Context, id string, sentID string, offset int) error
	AdvanceReply(ctx context.Context, id string, offset int) error
	RetryReaction(ctx context.Context, id string, at int64) error
	ClearReaction(ctx context.Context, id string) error
	MarkReacted(ctx context.Context, id string) error
	SaveReaction(ctx context.Context, id string, reaction string) error
}

func OpenJournal(path, binding string) (Journal, error) {
	store, err := dal.OpenFeishuJournal(path, binding)
	if err != nil {
		return nil, err
	}
	return journal{store}, nil
}
