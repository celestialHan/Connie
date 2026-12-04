package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/ipc"
)

func (d *Daemon) routerCLI(ctx context.Context, key string, request ipc.RouterRequest) (any, int) {
	runtime, ok := d.Host.(interface {
		RouterShellBinding(key string) (host.Evidence, bool)
	})
	if !ok {
		return object{"code": "unauthorized"}, http.StatusForbidden
	}
	proof, ok := runtime.RouterShellBinding(key)
	if !ok || !routerCLIPath(proof.Space, request.Path) {
		return object{"code": "unauthorized"}, http.StatusForbidden
	}
	var body any
	switch {
	case request.Method == http.MethodGet && len(request.Body) == 0:
	case request.Method == http.MethodPost && len(request.Body) != 0:
		body = request.Body
	default:
		return object{"code": "invalid_request"}, http.StatusBadRequest
	}
	fields := object{"role": "router", "space_id": proof.Space, "claim_id": proof.Claim}
	send := func(refresh bool) (json.RawMessage, error) {
		grant, err := d.roleCredential(ctx, fields, refresh)
		if err != nil {
			return nil, err
		}
		if current, ok := runtime.RouterShellBinding(key); !ok || current.Session != proof.Session ||
			current.Space != proof.Space || current.Claim != proof.Claim || proof.Turn != "" && current.Turn != proof.Turn {
			return nil, host.ErrBinding
		}
		return d.HTTP.Request(ctx, request.Method, request.Path, grant.Token, body, ipc.RouterLimit)
	}
	raw, err := send(false)
	if collabclient.IsAuthRejection(err) {
		raw, err = send(true)
	}
	if err == nil {
		return raw, http.StatusOK
	}
	if errors.Is(err, host.ErrBinding) {
		return object{"code": "unauthorized"}, http.StatusForbidden
	}
	var fault *collabclient.HTTPError
	if errors.As(err, &fault) {
		return object{"code": fault.Code}, fault.Status
	}
	return object{"code": "unavailable"}, http.StatusServiceUnavailable
}

func routerCLIPath(space, route string) bool {
	u, err := url.ParseRequestURI(route)
	if err != nil || u.IsAbs() || u.Host != "" || u.RawPath != "" || path.Clean(u.Path) != u.Path {
		return false
	}
	base := collabclient.Route("spaces", space)
	return u.Path == base || strings.HasPrefix(u.Path, base+"/")
}
