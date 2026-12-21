package request

import (
	"context"
	"net/http"

	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

type Executor func(ctx context.Context, input *model.CollabInput, action coordination.Action) (stage string, err error)

type Handler func(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute Executor)
