package task

import (
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

type Request struct {
	*collab.State
	Dependencies Dependencies
}

type Dependencies interface {
	Claim() (model.Object, error)
	ClaimEvent() (model.Object, error)
	DaemonMembership(b model.Object) (model.Object, error)
	DeliveryReceipt() (model.Object, error)
	Event(stream, kind, space string, seq int64, data model.Object) (model.Object, error)
	InFlight(worker string) (int, error)
	LatestRouterClaim(spaceID string) (model.Object, error)
	Notice(kind string, data model.Object) (model.Object, error)
	RegistrationView(w model.Object) (model.Object, error)
	SafeCollabName(value string) (string, error)
	SaveSpace(state string) error
	SettleRouter() error
	SettleSpace() error
	Work() (model.Object, error)
}
