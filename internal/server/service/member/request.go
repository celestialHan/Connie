package member

import (
	"context"
	"database/sql"

	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

type Request struct {
	*collab.State
	Dependencies Dependencies
}

type Dependencies interface {
	CancelCooperativeQueue(w model.Object) error
	CheckTaskClaimStart(cl model.Object) error
	Event(stream, kind, space string, seq int64, data model.Object) (model.Object, error)
	Initiator() bool
	LatestRouterClaim(spaceID string) (model.Object, error)
	Notice(kind string, data model.Object) (model.Object, error)
	QueueIdleRouterWake() error
	RedactUserText(ctx context.Context, result model.Object, query func(ctx context.Context, query string, args ...any) (*sql.Rows, error)) error
	RouterClaimEvent(cl model.Object, kind string, e model.Object) error
	SaveSpace(state string) error
	SettleSpace() error
	TaskClaimEvent(cl model.Object, kind string, e model.Object) error
}
