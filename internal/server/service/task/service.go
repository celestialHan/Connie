package task

import (
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

type Service interface {
	CancelCooperative(t model.Object, reason any) (model.Object, error)
	CancelCooperativeQueue(w model.Object) error
	CheckTaskClaimStart(cl model.Object) error
	CooperativeClaim(w model.Object) (model.Object, error)
	CooperativePrepare() (model.Object, error)
	Dispatch() (model.Object, error)
	RegisterArtifact() (model.Object, error)
	Report() (model.Object, error)
	ReportCapabilities() (model.Object, error)
	SpaceArtifacts(task string) ([]model.Object, error)
	TaskClaimEvent(cl model.Object, kind string, e model.Object) error
	UploadArtifact() (model.Object, error)
}

func New(state *collab.State, deps Dependencies) Service {
	return &request{State: state, Dependencies: deps}
}

type request struct {
	*collab.State
	Dependencies Dependencies
}

type Dependencies interface {
	DaemonMembership(b model.Object) (model.Object, error)
	Event(stream, kind, space string, seq int64, data model.Object) (model.Object, error)
	InFlight(worker string) (int, error)
	LatestRouterClaim(spaceID string) (model.Object, error)
	Notice(kind string, data model.Object) (model.Object, error)
	RegistrationView(w model.Object) (model.Object, error)
	SafeCollabName(value string) (string, error)
	SaveSpace(state string) error
	SettleRouter() error
	SettleSpace() error
}

var policy = collab.New()
