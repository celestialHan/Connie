package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"connie/internal/protocol/devicerpc"
	"connie/internal/server/handler/auth"
	"connie/internal/server/model"
)

type Call func(ctx context.Context, req devicerpc.Request) (model.Object, int)

type Client struct {
	Call  Call
	Login auth.Login
}

type deviceOptions struct {
	Space    string          `json:"space_id,omitempty"`
	Settings json.RawMessage `json:"settings,omitempty"`
	Revision string          `json:"revision,omitempty"`
}

func (opts deviceOptions) request(action string) devicerpc.Request {
	return devicerpc.Request{Method: action, Space: opts.Space, Settings: opts.Settings, Revision: opts.Revision}
}

// addLoginStatus includes the local login hint when available. A slow or unavailable
// device must not invalidate an authenticated workbench session.
func (call Call) addLoginStatus(ctx context.Context, opts deviceOptions, result model.Object) {
	if call == nil || result["authenticated"] != true {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	info, status := call(ctx, opts.request("codex_status"))
	if status == http.StatusOK {
		mergeLogin(result, info)
	}
}

func mergeLogin(result, info model.Object) {
	result["codex_login"], result["signing_in"] = info["codex_login"], info["signing_in"]
}

// HandleSession shares the browser endpoint with login. Only deviceOptions
// can travel to the paired Daemon, never the browser's login credentials.
func (c Client) HandleSession(w http.ResponseWriter, r *http.Request) (model.Object, int) {
	if c.Login == nil {
		return model.Object{"mode": "local"}, http.StatusOK
	}
	var req struct {
		auth.Request
		deviceOptions
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req) != nil {
		return nil, http.StatusBadRequest
	}
	if auth.IsLoginAction(req.Action) {
		result, status := c.Login.Handle(w, r, req.Request)
		if req.Action == "status" && status == http.StatusOK {
			c.Call.addLoginStatus(r.Context(), req.deviceOptions, result)
		}
		return result, status
	}
	return c.handleDevice(r, req.Action, req.deviceOptions)
}

func (c Client) handleDevice(r *http.Request, action string, opts deviceOptions) (model.Object, int) {
	switch action {
	case "codex_save", "codex_settings", "codex_scan", "codex_history", "codex_login":
	default:
		return nil, http.StatusBadRequest
	}
	result, status := c.Login.RequireSession(r)
	if status != http.StatusOK {
		return result, status
	}
	if c.Call == nil {
		return model.Object{"code": "unavailable"}, http.StatusServiceUnavailable
	}
	info, code := c.Call(r.Context(), opts.request(action))
	if action == "codex_login" && code == http.StatusOK {
		mergeLogin(result, info)
		return result, code
	}
	return info, code
}
