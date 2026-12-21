package coordination

import (
	"context"
	"log/slog"
	"os"
	"time"

	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/im"
	"connie/internal/server/service/internal/collab"
	"connie/internal/server/service/member"
	"connie/internal/server/service/space"
	"connie/internal/server/service/task"
)

// Service owns the transaction boundary shared by HTTP, IM and Daemon connections.
type Service interface {
	CheckHealth(ctx context.Context) error
	Epoch() string
	HandleRequest(ctx context.Context, input *model.CollabInput, action Action) (stage string, err error)
	PrepareConnection(input *model.CollabInput)
	ReadEvents(ctx context.Context, daemon, secret string, after int64) (model.Object, error)
	OpenMessageImage(image model.MessageImage) (*os.File, error)
	model.IMSource
	Feishu() im.Service
	Close() error
}

// Request binds the module services to the same input and transaction.
type Request interface {
	member.Service
	space.Service
	task.Service
	Input() *model.CollabInput
	GetIMSettings() (model.Object, error)
	UpdateIMSettings() (model.Object, error)
}

type Notifications interface {
	Activity(daemon string) (string, string)
	Wake(daemon string)
}

type Dependencies struct {
	Registry Registry
	Projects im.Projects
	Feishu   im.Config
	Now      func() time.Time
	Push     Notifications
	Log      func(ctx context.Context, level slog.Level, event string, fields ...any)
}

type Rules interface {
	Registration(v any) bool
	Digest(raw []byte) string
	ValidLogicalSession(v string) bool
	RedactBootstrapBearer(candidate string, registry map[string]model.Object, lengths []int, legacy bool) string
	WorkerSubject(daemon, owner, session, space string) string
	OwnsDevice(registry Registry, id string) bool
}

type rules struct{}

func NewRules() Rules { return rules{} }

var policy = collab.New()

func Open(dbPath, attachments string, paired bool, deps Dependencies) (Service, string, error) {
	s := &coordinator{deps: deps}
	verifier, err := im.New(deps.Feishu, deps.Now, s.transact)
	if err != nil {
		return nil, "config", err
	}
	s.feishu = verifier
	store, stage, err := dal.Open(dbPath, attachments)
	if err != nil {
		return nil, stage, err
	}
	epoch, existing, err := store.Initialize(paired, deps.Push.Wake, func(stage string) {
		deps.Log(context.Background(), slog.LevelError, "sqlite.transaction_failed", "reason", stage)
	})
	if err != nil {
		store.DB.Close()
		return nil, "sqlite_initialize", err
	}
	deps.Log(context.Background(), slog.LevelInfo, "sqlite.ready", "existing", existing)
	if existing {
		deps.Log(context.Background(), slog.LevelInfo, "server.restarted")
	}
	s.store, s.epoch = store, epoch
	return s, "", nil
}

func NewRequest(input *model.CollabInput, registry Registry, epoch string, tx *dal.Transaction, tokens dal.TokenReader) Request {
	req := newRequest(input, registry, epoch, nil, tokens)
	req.Tx = tx
	return req
}
