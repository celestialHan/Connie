package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/identity"
	"connie/internal/local/ipc"
	"connie/internal/local/localstore"
	"connie/internal/pkg/privatefs"
	"connie/internal/pkg/slogx"
	"github.com/gorilla/websocket"
)

func Run(ctx context.Context, home, origin, socket, instance, backend string, mock bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	managedIdentity, err := identity.Read(home)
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
	client, err := collabclient.New(origin)
	if err != nil {
		return err
	}
	runtime := host.New(ctx, filepath.Join(home, "router-home"), filepath.Join(home, "router-work"), backend, mock)
	defer runtime.Close()
	mode := "real"
	if mock {
		mode = "mock"
	}
	d := &Daemon{Store: store, Host: runtime, HTTP: client, ID: managedIdentity.Daemon, Token: managedIdentity.Control, Mode: mode, Workspace: filepath.Join(home, "data", "workspace"), Instance: instance}
	if userHome, err := os.UserHomeDir(); err == nil {
		d.codexHome = agentadapter.CodexHome(userHome, os.Getenv("CODEX_HOME"))
	}
	if d.Instance == "" {
		d.Instance = identity.ID()
	}
	facts := hostFacts{store: store}
	runtime.Configure(d.hostTool, facts)
	runtime.ConfigureServerOrigin(origin)
	runtime.ConfigureRouterSocket(socket)
	runtime.ConfigureRouterReplies(facts)
	runtime.ConfigureBootstrap(func(ctx context.Context, session, projectName string) error {
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.ready.Load() {
			return host.ErrUnavailable
		}
		_, err := d.startControlled(ctx, sessionCommand{Session: session, ProjectName: projectName, Request: session + ":create"})
		return err
	})
	runtime.ConfigureWorkerApproval(d.requestWorkerApproval)
	runtime.EnableWorker(filepath.Join(home, "worker-home"), d.Workspace)
	logger := slogx.NewJSONLogger(&slogx.ManagedLog{Path: filepath.Join(home, "logs", "daemon.log")})
	endpoint, listener, err := ipc.ListenWithRouter(socket, managedIdentity.User, func(ctx context.Context, raw json.RawMessage) (any, int) {
		var command sessionCommand
		if json.Unmarshal(raw, &command) != nil {
			return object{"code": "invalid_request"}, 400
		}
		switch command.Op {
		case "router_command_approval":
			var payload struct {
				Approval struct {
					Action string `json:"action"`
					ID     string `json:"id"`
				}
			}
			if json.Unmarshal(raw, &payload) != nil {
				return object{"code": "invalid_request"}, 400
			}
			var value any
			var err error
			switch payload.Approval.Action {
			case "status":
				return runtime.RouterApprovalStatus(command.Space), 200
			case "approve", "approve_session", "reject", "revoke_session":
				var state string
				state, err = runtime.ResolveRouterApproval(command.Space, payload.Approval.ID, payload.Approval.Action)
				value = object{"state": state}
			default:
				return object{"code": "invalid_request"}, 400
			}
			switch {
			case errors.Is(err, host.ErrBinding):
				return object{"code": "expired"}, 410
			case err != nil:
				return object{"code": "unavailable"}, 503
			default:
				return value, 200
			}
		case "status":
			return object{"state": "running", "ready": d.Ready(), "runtime": "go", "host_mode": mode,
				"host": runtime.Probe(), "instance": instance, "pid": os.Getpid()}, 200
		case "shutdown":
			cancel()
			return object{"state": "stopping", "instance": instance}, 200
		case "approvals":
			value, err := client.Request(ctx, http.MethodGet, collabclient.Route("approvals"), managedIdentity.User, nil, ipc.Limit)
			if err != nil {
				return object{"code": "unavailable"}, 503
			}
			return value, 200
		case "attach_cooperative", "start_cooperative", "cooperative_status", "member_credential", "claim_cooperative", "task_credential":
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
	}, d.routerCLI)
	if err != nil {
		return err
	}
	served := make(chan error, 1)
	go func() { served <- endpoint.Serve(listener) }()
	defer func() {
		deadline, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if endpoint.Shutdown(deadline) != nil {
			endpoint.Close()
		}
		slogx.Emit(logger, slog.LevelInfo, "daemon", "daemon.stopped")
	}()
	presenceDone := make(chan struct{})
	wakeup := make(chan struct{}, 1)
	go func() {
		defer close(presenceDone)
		dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
		d.maintainPresence(ctx, logger, &dialer, func() {
			select {
			case wakeup <- struct{}{}:
			default:
			}
		})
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
	return runCycles(ctx, served, tick.C, wakeup, func() {
		ready := d.Ready()
		if err = d.Cycle(ctx); err != nil && ctx.Err() == nil {
			slogx.Emit(logger, slog.LevelWarn, "daemon", "daemon.failed", "reason", "unavailable")
		} else if err == nil && !ready {
			slogx.Emit(logger, slog.LevelInfo, "daemon", "daemon.ready")
		}
	})
}

func runCycles(ctx context.Context, served <-chan error, tick <-chan time.Time, wakeup <-chan struct{}, cycle func()) error {
	for ctx.Err() == nil {
		// Consume both pending sources before entering the next serial Cycle.
		// A hint received during Cycle stays in the channel for the next round.
		select {
		case <-tick:
		default:
		}
		select {
		case <-wakeup:
		default:
		}
		cycle()
		select {
		case <-ctx.Done():
			return nil
		case err := <-served:
			return err
		case <-tick:
		case <-wakeup:
		}
	}
	return nil
}

func (d *Daemon) cooperativeControl(ctx context.Context, command sessionCommand) (any, int) {
	value, err := d.coop(ctx, command)
	if err == nil {
		return value, http.StatusOK
	}
	status, code := http.StatusServiceUnavailable, "unavailable"
	var fault *collabclient.HTTPError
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
