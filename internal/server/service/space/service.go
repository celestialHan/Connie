package space

import (
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

type Service interface {
	AcknowledgeInbox() (model.Object, error)
	AuthorizeUserSpace(space string) error
	CancelTask() (model.Object, error)
	ClaimWorkerTask() (model.Object, error)
	CreateSpace() (model.Object, error)
	CreateUserSpace() (model.Object, error)
	DeleteSpace() (model.Object, error)
	DeliveryReceipt() (model.Object, error)
	FinishProject() (model.Object, error)
	GetAgentSpace() (model.Object, error)
	GetInboxItem() (model.Object, error)
	GetTask() (model.Object, error)
	GetUserSpace() (model.Object, error)
	LatestRouterClaim(spaceID string) (model.Object, error)
	ListAgentWorkers() (model.Object, error)
	ListArtifacts() (model.Object, error)
	ListInbox() (model.Object, error)
	ListSpaceEvents() (model.Object, error)
	ListSpaces() (model.Object, error)
	ListTasks() (model.Object, error)
	Notice(kind string, data model.Object) (model.Object, error)
	NoticeWorkerCommandApproval() (model.Object, error)
	QueueIdleRouterWake() error
	ReadMessageImage() error
	RenameRouter() (model.Object, error)
	RenameSpace() (model.Object, error)
	RequestDecision() (model.Object, error)
	RouterClaimEvent(cl model.Object, kind string, e model.Object) error
	RouterReply() (model.Object, error)
	WorkerReply() (model.Object, error)
	SaveSpace(state string) error
	SendRouterMessage() (model.Object, error)
	SendUserMessage() (model.Object, error)
	SendWorkerMessage() (model.Object, error)
	SetSpawnAutoApproval(enabled bool) (model.Object, error)
	SettleRouter() error
	SettleSpace() error
	SteerTask() (model.Object, error)
	UserLog() (model.Object, error)
	UserMessage() (model.Object, error)
}

func New(state *collab.State, deps Dependencies) Service {
	return &request{State: state, Dependencies: deps}
}

type request struct {
	*collab.State
	Dependencies Dependencies
}

type Dependencies interface {
	CancelCooperative(t model.Object, reason any) (model.Object, error)
	ControlsClaim(claim model.Object) bool
	CooperativeClaim(w model.Object) (model.Object, error)
	Event(stream, kind, space string, seq int64, data model.Object) (model.Object, error)
	InFlight(worker string) (int, error)
	SpaceArtifacts(task string) ([]model.Object, error)
	Unsettled(worker string) (int, error)
	UserDaemonBinding(owner string) (model.Object, error)
	SafeCollabName(value string) (string, error)
	RequestedMemberName() (string, error)
	NoticeEvent(key string) (model.Object, error)
	Worker() (model.Object, error)
}

var policy = collab.New()
