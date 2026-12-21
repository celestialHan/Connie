// Package engine assembles Daemon services and manages their shared lifetime.
package engine

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/dispatcher"
	"connie/internal/daemon/inbox"
	"connie/internal/daemon/outbox"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/identity"
	"connie/internal/infra/slogx"
	"connie/internal/ipc"
	"connie/internal/serverapi"
)

type object = map[string]any

type Config struct {
	Home        string
	Workspace   string
	Socket      string
	Instance    string
	Identity    identity.Identity
	Store       *store.Store
	Client      *serverapi.HTTP
	HostService team.HostService
	// WrapHost optionally decorates local execution while keeping the same host for configuration and remote control.
	WrapHost func(base team.Host) team.Host
	// NewInbox defaults to inbox.New and is called once for the shared service.
	NewInbox func(config inbox.Config) inbox.Service
	Logger   *slog.Logger
	Stop     context.CancelFunc // Cancels the context shared by Run and the Agent runtime.
}

type Engine struct {
	auth.Client
	Store     *store.Store
	Host      team.Host
	Mode      string
	Instance  string
	Home      string
	Workspace string

	Team          team.Service
	Dispatcher    *dispatcher.Dispatcher
	Inbox         inbox.Service
	incoming      chan json.RawMessage
	resync, retry chan struct{}

	websocket   *serverapi.WebSocket
	logger      *slog.Logger
	hostService team.HostService
	drainTeam   func()
	local       ipc.Server
	outbox      outbox.Service
	discovery   *discovery

	ready atomic.Bool
	epoch string
}

func New(cfg Config) (*Engine, error) {
	d := &Engine{
		hostService: cfg.HostService,
		Client:      auth.Client{HTTP: cfg.Client, ID: cfg.Identity.Daemon, Token: cfg.Identity.Control},
		Store:       cfg.Store,
		Host:        cfg.HostService.GetHost(),
		Mode:        cfg.HostService.Mode(),
		Instance:    cfg.Instance,
		Home:        cfg.Home,
		Workspace:   cfg.Workspace,
		logger:      cfg.Logger,
	}
	// Unmanaged launches need a Worker instance ID but must report an empty generation to the CLI.
	if d.Instance == "" {
		d.Instance = identity.ID()
	}
	if cfg.WrapHost != nil {
		d.Host = cfg.WrapHost(d.Host)
	}
	d.initServices(cfg.NewInbox)
	if err := d.bindTransports(cfg); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *Engine) bindTransports(cfg Config) error {
	ws, err := serverapi.NewWebSocket(serverapi.WebSocketConfig{
		Home: d.Home, Origin: d.HTTP.Origin(), DaemonID: d.ID, Token: d.Token,
		Logger: d.logger, Handle: d.Dispatcher.DispatchRemote, Feed: serverapi.EventFeed{Checkpoint: d.Inbox.GetCheckpoint, Receive: d.receiveEvents, Resync: d.Resync},
	})
	if err != nil {
		return err
	}
	d.websocket = ws
	d.Dispatcher.Local = dispatcher.LocalControl{
		UserToken: cfg.Identity.User, Generation: cfg.Instance, Stop: cfg.Stop,
		Ready: d.Ready, Connected: ws.Ready,
	}
	d.local = ipc.Server{
		Socket: cfg.Socket, Token: cfg.Identity.User, Stop: cfg.Stop,
		Handle: d.Dispatcher.DispatchIPC, Router: d.Dispatcher.DispatchRouterCLI, Worker: d.Dispatcher.DispatchWorkerCLI,
	}
	return nil
}

func (d *Engine) initServices(newInbox func(config inbox.Config) inbox.Service) {
	d.discovery = newDiscovery(d.Host.Probe, d.Mode, d.logger, func(ctx context.Context, id string, body object) error {
		return d.Post(ctx, d.Path()+"/capabilities", id, body, nil)
	})
	d.outbox = outbox.New(d.Store, &d.Client, d.logger)
	d.Team, d.drainTeam = team.New(team.Config{
		Client: &d.Client, Store: d.Store, Host: d.Host, Hooks: d.hostService.GetHooks(), Mode: d.Mode,
		Home: d.Home, Workspace: d.Workspace, Instance: d.Instance,
		Outbox: d.outbox, Ready: d.Ready, Resync: d.Resync, Logger: d.logger,
	})
	d.initEvents()
	if newInbox == nil {
		newInbox = inbox.New
	}
	cfg := inbox.Config{
		Client: &d.Client, Store: d.Store, ObserveEpoch: d.observeEpoch,
		HandleInboxEvents: d.Team.HandleInboxEvents, Logger: d.logger, Retry: d.retryEvents,
	}
	if d.Mode != "mock" {
		cfg.Runtime = runtime.Local()
	}
	d.Inbox = newInbox(cfg)
	d.Dispatcher = &dispatcher.Dispatcher{
		Client: &d.Client, Host: d.Host, Device: d.hostService.GetDeviceControl(), Mode: d.Mode,
		Team: d.Team, Inbox: d.Inbox, Changed: d.discovery.changed, Resync: d.Resync,
	}
}

func (d *Engine) Ready() bool { return d.ready.Load() }

// The feed reader serializes admission. Finish all jobs that can still use
// the old credentials before dropping them, including asynchronous reminders.
func (d *Engine) drainExecution() {
	d.ready.Store(false)
	d.drainTeam()
	d.Inbox.WaitForDeliveries()
}

func (d *Engine) observeEpoch(epoch string) {
	if d.epoch == epoch {
		return
	}
	if d.epoch != "" {
		d.drainExecution()
		d.InvalidateCredentials()
		d.hostService.InvalidateCredentials()
		d.discovery.changed()
	}
	d.epoch = epoch
}

func (d *Engine) Run(ctx context.Context) error {
	stopIPC, err := d.local.Listen()
	if err != nil {
		return err
	}
	var services sync.WaitGroup
	services.Go(func() { d.websocket.Run(ctx) })
	services.Go(func() { d.RunServices(ctx) })
	<-ctx.Done()
	err = stopIPC()
	services.Wait()
	slogx.Emit(d.logger, slog.LevelInfo, "daemon", "daemon.stopped")
	return err
}

// RunServices owns the execution lifetime independently of the two listeners.
func (d *Engine) RunServices(ctx context.Context) {
	defer d.outbox.Close()
	if !d.discovery.register(ctx) {
		return
	}
	var jobs sync.WaitGroup
	jobs.Go(func() { d.discovery.run(ctx, d.hostService.WatchAgents) })
	// Do not replay a previous process's outbox until the authenticated
	// feed has validated the store identity and delivered a complete snapshot.
	var start sync.Once
	d.runEvents(ctx, d.websocket.EventPush, func() {
		if !d.ready.Swap(true) {
			slogx.Emit(d.logger, slog.LevelInfo, "daemon", "daemon.ready")
		}
		start.Do(func() { d.startDelivery(ctx, &jobs) })
	})
	d.drainExecution()
	jobs.Wait()
}

func (d *Engine) startDelivery(ctx context.Context, jobs *sync.WaitGroup) {
	jobs.Go(func() { d.RunRenewals(ctx) })
	jobs.Go(func() { d.outbox.RunDelivery(ctx) })
	jobs.Go(func() { d.Team.RunSettlements(ctx) })
}
