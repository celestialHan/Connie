package app

import (
	"context"
	"errors"

	"connie/server"
	"connie/server/internal/control"
	"connie/server/internal/daemon"
	"connie/server/internal/lifecycle"
)

func workbenchSessions(generation string) func(context.Context, string, string) (server.Object, string) {
	return func(ctx context.Context, space, session string) (server.Object, string) {
		home, err := lifecycle.Home()
		if err != nil {
			return nil, "not_ready"
		}
		instance, err := lifecycle.Load(home)
		if err != nil || instance.Server == nil || instance.Server.Generation != generation || instance.Daemon == nil {
			return nil, "not_ready"
		}
		identity, err := daemon.ReadIdentity(home)
		if err != nil {
			return nil, "not_ready"
		}
		op := "list_local_sessions"
		if session != "" {
			op = "attach_local_session"
		}
		var result server.Object
		err = control.Call(ctx, instance.Socket(), identity.User, map[string]string{"op": op, "space_id": space, "session_id": session}, &result)
		var rejected *control.ResponseError
		if errors.As(err, &rejected) {
			return nil, rejected.Code
		}
		if err != nil {
			return nil, "not_ready"
		}
		return result, ""
	}
}
