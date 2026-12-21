package collab

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"os"
	"path/filepath"

	"connie/internal/identity"
	"connie/internal/infra/privatefs"
	"connie/internal/ipc"
	"connie/internal/runtime"
	"connie/internal/serverapi"
)

type userSession struct {
	Server string `json:"server"`
	Token  string `json:"token"`
}

type connection struct {
	client        *serverapi.HTTP
	origin, token string
	managedRouter bool
	send          func(method, path string, body any) (map[string]any, error)
}

func (conn connection) get(path string) (map[string]any, error) {
	return conn.send(http.MethodGet, path, nil)
}

func (conn connection) post(request, path string, payload map[string]any) (map[string]any, error) {
	if request == "" {
		request = identity.ID()
	}
	payload["request_id"] = request
	return conn.send(http.MethodPost, path, payload)
}

func (conn *connection) userCredentials(ctx context.Context, home string, current runtime.Instance, name string) error {
	var saved userSession
	e := privatefs.ReadJSON(filepath.Join(home, "user.json"), &saved)
	if e == nil && name != "login" {
		if conn.origin != "" && conn.origin != saved.Server {
			return errors.New("user session origin mismatch")
		}
		conn.origin, conn.token = saved.Server, saved.Token
	} else if e != nil && !os.IsNotExist(e) {
		return e
	}
	if conn.token == "" && current.Port != 0 && conn.origin == current.Origin() {
		if err := current.VerifyServer(ctx); err != nil {
			return err
		}
		id, err := identity.Read(home)
		if err != nil {
			return err
		}
		conn.token = id.User
	}

	return nil
}

func routerSender(ctx context.Context, routerSocket, routerKey string) func(method, path string, body any) (map[string]any, error) {
	return func(method, path string, body any) (map[string]any, error) {
		request := ipc.RouterRequest{Method: method, Path: path}
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			request.Body = raw
		}
		var raw json.RawMessage
		if err := ipc.CallRouter(ctx, routerSocket, routerKey, request, &raw); err != nil {
			return nil, err
		}
		return serverapi.DecodeResult(raw, routerKey)
	}
}

func (conn *connection) connect(ctx context.Context, name string, newClient func(origin string) (*serverapi.HTTP, error)) error {
	if conn.origin == "" || conn.token == "" {
		if name == "send" {
			return flag.ErrHelp
		}
		return errors.New("session credential required")
	}
	client, err := newClient(conn.origin)
	if err != nil {
		return err
	}
	conn.client = client
	conn.send = func(method, path string, body any) (map[string]any, error) {
		return serverapi.RequestResult(ctx, client, method, path, conn.token, body)
	}
	return nil
}
