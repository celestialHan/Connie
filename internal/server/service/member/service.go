package member

import (
	"context"

	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

type Service interface {
	Approvals() (model.Object, error)
	Attach() (model.Object, error)
	Authenticate() error
	CheckSpawnTicket(sp model.Object) error
	Claim() (model.Object, error)
	ClaimEvent() (model.Object, error)
	ControlsClaim(claim model.Object) bool
	CooperativeRegistration() (model.Object, error)
	DaemonMembership(b model.Object) (model.Object, error)
	DeleteWorker() (model.Object, error)
	DeliverToken(out model.Object) (model.Object, error)
	Detach() (model.Object, error)
	Events() (model.Object, error)
	GetSpawn() (model.Object, error)
	InFlight(worker string) (int, error)
	Issue() (model.Object, error)
	NoticeEvent(key string) (model.Object, error)
	PublicSpawn(sp model.Object) model.Object
	PushEvents() (model.Object, error)
	RedeemSpawn() (model.Object, error)
	RefreshWorkerPresence() error
	RegistrationView(w model.Object) (model.Object, error)
	RenameWorker() (model.Object, error)
	RequestSpawn() (model.Object, error)
	RequestedMemberName() (string, error)
	ResolveSpawn() (model.Object, error)
	SafeCollabName(value string) (string, error)
	Unsettled(worker string) (int, error)
	UserDaemonBinding(owner string) (model.Object, error)
	UserWorkers(space string) (model.Object, error)
	Worker() (model.Object, error)
}

func New(state *collab.State, deps Dependencies) Service {
	return &request{State: state, Dependencies: deps}
}

type request struct {
	*collab.State
	Dependencies Dependencies
}

type Dependencies interface {
	CancelCooperativeQueue(w model.Object) error
	CheckTaskClaimStart(cl model.Object) error
	Event(stream, kind, space string, seq int64, data model.Object) (model.Object, error)
	LatestRouterClaim(spaceID string) (model.Object, error)
	Notice(kind string, data model.Object) (model.Object, error)
	QueueIdleRouterWake() error
	RedactUserText(ctx context.Context, result model.Object) error
	RouterClaimEvent(cl model.Object, kind string, e model.Object) error
	SaveSpace(state string) error
	SettleSpace() error
	TaskClaimEvent(cl model.Object, kind string, e model.Object) error
}

var policy = collab.New()
