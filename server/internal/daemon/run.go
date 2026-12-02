package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"connie/server/internal/control"
	"connie/server/internal/host"
	"connie/server/internal/localsession"
	"connie/server/internal/localstore"
	"connie/server/internal/privatefs"
	"connie/server/pkg/log"
)

type Identity struct {
	Version int    `json:"schema_version"`
	User    string `json:"user"`
	Control string `json:"control"`
	Daemon  string `json:"daemon_id"`
}

func ReadIdentity(home string) (Identity, error) {
	var identity Identity
	dir := filepath.Join(home, "config")
	if err := privatefs.CheckDirectory(dir); err != nil {
		return identity, err
	}
	f, err := privatefs.Open(filepath.Join(dir, "identity.json"), os.O_RDONLY, false)
	if err != nil {
		return identity, err
	}
	defer f.Close()
	err = json.NewDecoder(io.LimitReader(f, 8192)).Decode(&identity)
	if err == nil && (identity.Version != 1 || identity.User == "" || identity.Control == "" || identity.User == identity.Control || identity.Daemon == "") {
		err = errors.New("invalid managed identity")
	}
	return identity, err
}

func Run(ctx context.Context, home, origin, socket, instance, backend string, mock bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	identity, err := ReadIdentity(home)
	if err != nil {
		return err
	}
	runDir := filepath.Join(home, "run")
	if err := privatefs.CheckDirectory(runDir); err != nil {
		return err
	}
	lock, err := privatefs.Lock(filepath.Join(runDir, "go-daemon.lock"), false)
	if err != nil {
		return err
	}
	defer lock.Close()
	store, err := localstore.Open(filepath.Join(home, "data", "daemon.db"))
	if err != nil {
		return err
	}
	defer store.Close()
	client, err := NewHTTP(origin)
	if err != nil {
		return err
	}
	runtime := host.New(ctx, filepath.Join(home, "router-home"), filepath.Join(home, "router-work"), backend, mock)
	defer runtime.Close()
	mode := "real"
	if mock {
		mode = "mock"
	}
	d := &Daemon{Store: store, Host: runtime, HTTP: client, ID: identity.Daemon, Token: identity.Control, Mode: mode, Workspace: filepath.Join(home, "data", "workspace"), Instance: instance}
	if userHome, err := os.UserHomeDir(); err == nil {
		d.codexHome = localsession.CodexHome(userHome, os.Getenv("CODEX_HOME"))
	}
	if d.Instance == "" {
		d.Instance = host.ID()
	}
	facts := hostFacts{store: store}
	runtime.Configure(d.hostTool, facts)
	runtime.ConfigureServerOrigin(origin)
	runtime.ConfigureRouterReplies(facts)
	runtime.ConfigureBootstrap(func(ctx context.Context, session, goal string) error {
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.ready.Load() {
			return host.ErrUnavailable
		}
		_, err := d.startControlled(ctx, sessionCommand{Session: session, Goal: goal, Request: session + ":create"})
		return err
	})
	runtime.EnableWorker(filepath.Join(home, "worker-home"), d.Workspace)
	logger := log.NewJSONLogger(&log.ManagedLog{Path: filepath.Join(home, "logs", "daemon.log")})
	ipc, listener, err := control.Listen(socket, identity.User, func(ctx context.Context, raw json.RawMessage) (any, int) {
		var command sessionCommand
		if json.Unmarshal(raw, &command) != nil {
			return object{"code": "invalid_request"}, 400
		}
		switch command.Op {
		case "status":
			return object{"state": "running", "ready": d.Ready(), "runtime": "go", "host_mode": mode,
				"host": runtime.Probe(), "instance": instance, "pid": os.Getpid()}, 200
		case "shutdown":
			cancel()
			return object{"state": "stopping", "instance": instance}, 200
		case "approvals":
			value, err := client.Request(ctx, http.MethodGet, Route("approvals"), identity.User, nil, control.Limit)
			if err != nil {
				return object{"code": "unavailable"}, 503
			}
			return value, 200
		case "attach_cooperative", "start_cooperative", "cooperative_status", "member_credential", "claim_cooperative", "task_credential", "link_codex_thread":
			return d.cooperativeControl(ctx, command)
		case "list_local_sessions", "attach_local_session":
			return d.localSessions(ctx, home, command)
		case "open_session":
			value, err := d.openSession(ctx, command.CWD)
			if err != nil {
				return object{"code": "not_ready"}, 409
			}
			return value, 200
		case "start_controlled":
			d.mu.Lock()
			defer d.mu.Unlock()
			if !d.ready.Load() {
				return object{"code": "not_ready"}, 409
			}
			value, err := d.startControlled(ctx, command)
			if err != nil {
				return object{"code": "not_ready"}, 409
			}
			return value, 200
		case "attach":
			if command.Space == "" || command.Session == "" || command.Request == "" {
				return object{"code": "invalid_request"}, 400
			}
			d.mu.Lock()
			defer d.mu.Unlock()
			if !d.ready.Load() {
				return object{"code": "not_ready"}, 409
			}
			w, err := d.attachment(ctx, command.Space, command.Request, command.Session, command.Name, nil)
			if err != nil {
				return object{"code": "not_ready"}, 409
			}
			return w, 200
		case "controlled_context", "controlled_member_credential", "controlled_question", "detach_controlled":
			d.mu.Lock()
			defer d.mu.Unlock()
			if !d.ready.Load() {
				return object{"code": "not_ready"}, 409
			}
			value, err := d.controlledSession(ctx, command)
			if err != nil {
				return object{"code": "not_ready"}, 409
			}
			return value, 200
		case "worker_status", "intervene":
			return d.workerStatus(ctx, command.Worker, command.Op == "intervene")
		default:
			return object{"code": "invalid_request"}, 400
		}
	})
	if err != nil {
		return err
	}
	served := make(chan error, 1)
	go func() { served <- ipc.Serve(listener) }()
	defer func() {
		deadline, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if ipc.Shutdown(deadline) != nil {
			ipc.Close()
		}
		log.Emit(logger, slog.LevelInfo, "daemon", "daemon.stopped")
	}()
	presenceDone := make(chan struct{})
	go func() {
		defer close(presenceDone)
		d.maintainPresence(ctx, logger)
	}()
	defer func() {
		cancel()
		<-presenceDone
	}()
	if !mock && d.codexHome != "" {
		deliveryDone := make(chan struct{})
		go func() {
			defer close(deliveryDone)
			d.deliverCooperativeInbox(ctx, logger)
		}()
		defer func() {
			cancel()
			<-deliveryDone
		}()
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		ready := d.Ready()
		if err = d.Cycle(ctx); err != nil && ctx.Err() == nil {
			log.Emit(logger, slog.LevelWarn, "daemon", "daemon.failed", "reason", "unavailable")
		} else if err == nil && !ready {
			log.Emit(logger, slog.LevelInfo, "daemon", "daemon.ready")
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-served:
			return err
		case <-tick.C:
		}
	}
}

func (d *Daemon) cooperativeControl(ctx context.Context, command sessionCommand) (any, int) {
	value, err := d.coop(ctx, command)
	if err == nil {
		return value, http.StatusOK
	}
	status, code := http.StatusServiceUnavailable, "unavailable"
	var fault *HTTPError
	switch {
	case errors.As(err, &fault):
		status, code = fault.Status, fault.Code
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		if code == "" {
			code = "server_rejected"
		}
	case errors.Is(err, host.ErrBinding):
		status, code = http.StatusBadRequest, "invalid_binding"
	}
	response := object{"code": code}
	if command.Op == "claim_cooperative" {
		var unsent *claimNotSent
		switch {
		case errors.As(err, &unsent):
			response["claim_outcome"] = "not_sent"
		case fault != nil && fault.Code != "" && (status == 400 || status == 401 || status == 403 || status == 404 || status == 409 || status == 410):
			response["claim_outcome"] = "rejected"
		default:
			response["claim_outcome"] = "unknown"
			if fault == nil {
				status, response["code"] = http.StatusServiceUnavailable, "claim_outcome_unknown"
			}
		}
	}
	return response, status
}
