package cli

import (
	"context"
	"errors"

	"connie/internal/cli/home"
	"connie/internal/local/identity"
	"connie/internal/local/ipc"
	"connie/internal/pkg/wirejson"
	"connie/internal/server"
)

func workbenchSessions(generation string) server.WorkbenchSessions {
	return func(ctx context.Context, space, session string) (wirejson.Object, string) {
		dir, err := home.Home()
		if err != nil {
			return nil, "not_ready"
		}
		instance, err := home.Load(dir)
		if err != nil || instance.Server == nil || instance.Server.Generation != generation || instance.Daemon == nil {
			return nil, "not_ready"
		}
		identity, err := identity.Read(dir)
		if err != nil {
			return nil, "not_ready"
		}
		op := "list_local_sessions"
		if session != "" {
			op = "attach_local_session"
		}
		var result wirejson.Object
		err = ipc.Call(ctx, instance.Socket(), identity.User, map[string]string{"op": op, "space_id": space, "session_id": session}, &result)
		var rejected *ipc.ResponseError
		if errors.As(err, &rejected) {
			return nil, rejected.Code
		}
		if err != nil {
			return nil, "not_ready"
		}
		return result, ""
	}
}
