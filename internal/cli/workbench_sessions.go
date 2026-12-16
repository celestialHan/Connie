package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"connie/internal/cli/home"
	"connie/internal/local/identity"
	"connie/internal/local/ipc"
	"connie/internal/pkg/wirejson"
	"connie/internal/server"
)

func workbenchSessions(generation string) server.WorkbenchSessions {
	return func(ctx context.Context, space, session string) (wirejson.Object, string) {
		op := "list_local_sessions"
		if session != "" {
			op = "attach_local_session"
		}
		result, err := workbenchControl(ctx, generation, wirejson.Object{"op": op, "space_id": space, "session_id": session})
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

func workbenchRouterApproval(generation string) server.WorkbenchRouterApproval {
	return func(ctx context.Context, space string, body wirejson.Object) (wirejson.Object, int) {
		// Old Daemons must not interpret a new unsigned challenge request as approval.
		result, err := workbenchControl(ctx, generation, wirejson.Object{
			"op": "passkey_approval", "space_id": space, "approval": body,
		})
		var rejected *ipc.ResponseError
		if errors.As(err, &rejected) {
			return wirejson.Object{"code": rejected.Code}, rejected.Status
		}
		if err != nil {
			return wirejson.Object{"code": "unavailable"}, http.StatusServiceUnavailable
		}
		if result["code"] == "passkey_required" {
			return result, http.StatusPreconditionRequired
		}
		return result, http.StatusOK
	}
}

func workbenchControl(ctx context.Context, generation string, operation wirejson.Object) (wirejson.Object, error) {
	dir, err := home.Home()
	if err != nil {
		return nil, err
	}
	instance, err := home.Load(dir)
	if err != nil || instance.Server == nil || instance.Server.Generation != generation || instance.Daemon == nil {
		return nil, errors.New("local Daemon is unavailable")
	}
	identity, err := identity.Read(dir)
	if err != nil {
		return nil, err
	}
	var result wirejson.Object
	err = ipc.Call(ctx, instance.Socket(), identity.User, operation, &result)
	return result, err
}

func workbenchLogin(generation string) server.WorkbenchLogin {
	dir, err := home.Home()
	if err == nil {
		if _, err = os.Lstat(filepath.Join(dir, "config", "google.json")); errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	return func(ctx context.Context, session string, req server.WorkbenchRequest) (wirejson.Object, int) {
		op := wirejson.Object{"op": "workbench_login", "action": req.Action, "session": session, "nonce": req.Nonce,
			"credential": req.Credential, "space_id": req.Space, "settings": req.Settings, "revision": req.Revision}
		result, err := workbenchControl(ctx, generation, op)
		var rejected *ipc.ResponseError
		if errors.As(err, &rejected) {
			return wirejson.Object{"code": rejected.Code}, rejected.Status
		}
		if err != nil {
			return wirejson.Object{"code": "unavailable"}, 503
		}
		return result, 200
	}
}
