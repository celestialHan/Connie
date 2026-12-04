package space

import (
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

type Request struct {
	*collab.State
	Dependencies Dependencies
}

type Dependencies interface {
	Artifact() (model.Object, error)
	Attach() (model.Object, error)
	CancelCooperative(t model.Object, reason any) (model.Object, error)
	ControlsClaim(claim model.Object) bool
	CooperativeClaim(w model.Object) (model.Object, error)
	CooperativePrepare() (model.Object, error)
	CooperativeRegistration() (model.Object, error)
	Detach() (model.Object, error)
	Dispatch() (model.Object, error)
	Event(stream, kind, space string, seq int64, data model.Object) (model.Object, error)
	InFlight(worker string) (int, error)
	Initiator() bool
	Report() (model.Object, error)
	SpaceArtifacts(task string) ([]model.Object, error)
	Unsettled(worker string) (int, error)
	UserDaemonBinding(owner string) (model.Object, error)
	SafeCollabName(value string) (string, error)
	RequestedMemberName() (string, error)
	UserWorkers(space string) (model.Object, error)
	WorkItem(key string) (model.Object, error)
	Worker() (model.Object, error)
}
