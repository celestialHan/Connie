package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/team"
	"connie/internal/ipc"
	"connie/internal/serverapi"
)

// DispatchRouterCLI authenticates the shell independently of local user commands.
func (d *Dispatcher) DispatchRouterCLI(ctx context.Context, key string, request ipc.RouterRequest) (any, int) {
	rt, ok := d.Host.(team.RouterCLI)
	if !ok {
		return object{"code": "unauthorized"}, http.StatusForbidden
	}
	proof, ok := rt.RouterShellBinding(key)
	if !ok {
		return object{"code": "unauthorized"}, http.StatusForbidden
	}
	route, ok := routerCLIPath(proof.Space, request.Path)
	if !ok {
		return object{"code": "unauthorized"}, http.StatusForbidden
	}
	body, err := routerBody(proof, route, request)
	if errors.Is(err, runtime.ErrBinding) {
		return object{"code": "missing_scope"}, http.StatusForbidden
	}
	if err != nil {
		return object{"code": "invalid_request"}, http.StatusBadRequest
	}
	raw, err := auth.WithRouterCredential(ctx, d.Client, proof.Space, proof.Claim, func(token string) (json.RawMessage, error) {
		if current, ok := rt.RouterShellBinding(key); !ok || current.Spec.ExecutionRef() != proof.Spec.ExecutionRef() ||
			proof.Turn != "" && current.Turn != proof.Turn {
			return nil, runtime.ErrBinding
		}
		return d.Client.HTTP.Request(ctx, request.Method, request.Path, token, body, ipc.AgentLimit)
	})
	if err == nil && request.Method == http.MethodPost && strings.HasSuffix(route, "/ack") && d.Resync != nil {
		d.Resync()
	}
	if err == nil {
		return raw, http.StatusOK
	}
	if errors.Is(err, runtime.ErrBinding) {
		return object{"code": "unauthorized"}, http.StatusForbidden
	}
	var fault *serverapi.HTTPError
	if errors.As(err, &fault) {
		return object{"code": fault.Code}, fault.Status
	}
	return object{"code": "unavailable"}, http.StatusServiceUnavailable
}

func routerCLIPath(space, route string) (string, bool) {
	u, err := url.ParseRequestURI(route)
	if err != nil || u.IsAbs() || u.Host != "" || u.RawPath != "" || path.Clean(u.Path) != u.Path {
		return "", false
	}
	base := serverapi.Route("spaces", space)
	return u.Path, u.Path == base || strings.HasPrefix(u.Path, base+"/")
}

// Derive task scope and spawn attribution from the verified turn.
func routerBody(proof model.Evidence, route string, request ipc.RouterRequest) (any, error) {
	if request.Method == http.MethodGet && len(request.Body) == 0 {
		return nil, nil
	}
	if request.Method != http.MethodPost || len(request.Body) == 0 {
		return nil, serverapi.ErrInvalidInput
	}
	base := serverapi.Route("spaces", proof.Space)
	if route != base+"/tasks" && route != base+"/spawns" {
		return request.Body, nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(request.Body, &fields) != nil || fields == nil {
		return nil, serverapi.ErrInvalidInput
	}
	if route == base+"/tasks" {
		if len(proof.Scope) == 0 {
			return nil, runtime.ErrBinding
		}
		fields["scope"] = proof.Scope
	} else {
		delete(fields, "source_item_id")
		if proof.InboxItem != "" {
			fields["source_item_id"], _ = json.Marshal(proof.InboxItem)
		}
	}
	return fields, nil
}
