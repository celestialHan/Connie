// Package ipc implements the authenticated local HTTP control channel.
package ipc

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"connie/internal/infra/privatefs"
)

const Limit = 16 * 1024
const AgentLimit = 4 * 1024 * 1024
const WorkerSocketEnv = "CONNIE_WORKER_SOCKET"
const WorkerKeyEnv = "CONNIE_WORKER_SESSION"
const RouterSocketEnv = "CONNIE_ROUTER_SOCKET"
const RouterKeyEnv = "CONNIE_ROUTER_SESSION"

type ResponseError struct {
	Status       int    `json:"-"`
	Code         string `json:"code"`
	ClaimOutcome string `json:"claim_outcome"`
}

func (e *ResponseError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("control request rejected: HTTP %d", e.Status)
	}
	return fmt.Sprintf("control request rejected: HTTP %d (%s)", e.Status, e.Code)
}

// DialError proves the one-shot local transport never established a connection.
type DialError struct{ cause error }

func (e *DialError) Error() string { return e.cause.Error() }
func (e *DialError) Unwrap() error { return e.cause }

type Handler func(ctx context.Context, raw json.RawMessage) (any, int)

type RouterRequest struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Body   json.RawMessage `json:"body,omitempty"`
}

type WorkerHandler func(ctx context.Context, key string, request SessionRequest) (any, int)

type RouterHandler func(ctx context.Context, key string, request RouterRequest) (any, int)

func Listen(path, token string, handle Handler) (*http.Server, net.Listener, error) {
	return ListenWithAgents(path, token, handle, nil, nil)
}

func ListenWithAgents(path, token string, handle Handler, router RouterHandler, worker WorkerHandler) (*http.Server, net.Listener, error) {
	if token == "" {
		return nil, nil, errors.New("missing IPC token")
	}
	if err := privatefs.CheckDirectory(filepath.Dir(path)); err != nil {
		return nil, nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, nil, err
	}
	server := &http.Server{
		ErrorLog:          log.New(io.Discard, "", 0),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 15 * time.Second,
		MaxHeaderBytes: 4096,
		Handler:        authenticatedHandler(token, handle, router, worker),
	}
	return server, listener, nil
}

func authenticatedHandler(token string, handle Handler, router RouterHandler, worker WorkerHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		auth := r.Header.Values("Authorization")
		isRouter := r.URL.RequestURI() == "/router" && router != nil
		isWorker := r.URL.RequestURI() == "/worker" && worker != nil
		isSession := r.URL.RequestURI() == "/session"
		isControl := (isSession || r.URL.RequestURI() == "/control") && len(auth) == 1 &&
			subtle.ConstantTimeCompare([]byte(auth[0]), []byte("Bearer "+token)) == 1
		if r.Method != http.MethodPost || len(auth) != 1 || !isRouter && !isWorker && !isControl {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"code":"unauthorized"}`)
			return
		}
		key := ""
		limit := Limit
		if isSession {
			limit = AgentLimit
		}
		if isRouter || isWorker {
			var ok bool
			key, ok = strings.CutPrefix(auth[0], "Bearer ")
			if !ok || len(key) != 32 {
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, `{"code":"unauthorized"}`)
				return
			}
			limit = AgentLimit
		}
		defer r.Body.Close()
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(limit)))
		if err != nil || r.Header.Get("Content-Type") != "application/json" || !json.Valid(body) || !strings.HasPrefix(strings.TrimSpace(string(body)), "{") {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"code":"invalid_request"}`)
			return
		}
		if isRouter {
			var request RouterRequest
			if err := json.Unmarshal(body, &request); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"code":"invalid_request"}`)
				return
			}
			value, status := router(r.Context(), key, request)
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(value)
			return
		}
		if isWorker {
			var request SessionRequest
			if err := json.Unmarshal(body, &request); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"code":"invalid_request"}`)
				return
			}
			value, status := worker(r.Context(), key, request)
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(value)
			return
		}
		if isSession {
			// A larger collaboration payload cannot be used to invoke a control operation.
			body = append(append([]byte(`{"op":"session","request":`), body...), '}')
		}
		value, status := handle(r.Context(), body)
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(value)
	})
}

func CheckSocket(path string) error {
	if err := privatefs.CheckDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) || info.Mode().Type() != os.ModeSocket || info.Mode().Perm() != 0600 {
		return errors.New("unsafe control socket")
	}
	return nil
}

func Call(ctx context.Context, path, token string, operation any, out any) error {
	return call(ctx, path, "/control", token, operation, out, Limit)
}

func CallRouter(ctx context.Context, path, key string, request RouterRequest, out *json.RawMessage) error {
	return call(ctx, path, "/router", key, request, out, AgentLimit+1)
}

func call(ctx context.Context, path, route, token string, operation, out any, limit int) error {
	body, err := json.Marshal(operation)
	if err != nil {
		return err
	}
	if len(body) > limit {
		return errors.New("control request too large")
	}
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if err := CheckSocket(path); err != nil {
			return nil, &DialError{err}
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		if err != nil {
			return nil, &DialError{err}
		}
		return conn, nil
	}}
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, Timeout: 18 * time.Second, CheckRedirect: func(request *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://connie.local"+route, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if err != nil {
		return err
	}
	if len(raw) > limit {
		return errors.New("control response too large")
	}
	if res.StatusCode != http.StatusOK {
		fault := &ResponseError{Status: res.StatusCode}
		if json.Unmarshal(raw, fault) != nil {
			return &ResponseError{Status: res.StatusCode}
		}
		return fault
	}
	return json.Unmarshal(raw, out)
}
