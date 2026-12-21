// Package team manages local membership, scheduling and Agent execution.
package team

import (
	"context"
	"log/slog"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/outbox"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/execution"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/daemon/team/internal/sessionlock"
	"connie/internal/daemon/team/internal/shared"
	"connie/internal/daemon/team/router"
	"connie/internal/daemon/team/worker"
)

// Service handles durable events and authenticated commands on one device.
type Service interface {
	// Project membership. A session can join directly or be selected by the workbench.
	StartProject(ctx context.Context, registration model.Registration, projectName string) (*model.SessionBinding, error)
	AttachSession(ctx context.Context, registration model.Registration) (*model.SessionBinding, error)
	DetachSession(ctx context.Context, ref model.SessionRef) (*model.SessionBinding, error)
	ListLocalSessions(ctx context.Context, space string) ([]LocalSession, error)
	AttachLocalSession(ctx context.Context, space, sessionID string) (model.Worker, error)

	// Inbox delivery
	HandleInboxEvents(ctx context.Context, events Events) error

	// Local diagnostics
	GetWorkerStatus(id string) (*model.WorkerStatus, error)

	// Worker communication
	GetContext(ctx context.Context, caller Caller) (*model.WorkerContext, error)
	ReadInbox(ctx context.Context, caller Caller, query model.InboxQuery) (*model.InboxResponse, error)
	SendMessage(ctx context.Context, caller Caller, requestID, text, replyTo string) (*model.MessageReceipt, error)
	ReplyToUser(ctx context.Context, caller Caller, requestID, text, replyTo string) (*model.MessageReceipt, error)

	// Task execution
	RunSettlements(ctx context.Context)
	ClaimTask(ctx context.Context, caller Caller, taskID, requestID string) (*model.TaskClaim, error)
	AddArtifact(ctx context.Context, caller Caller, file, requestID string) (*model.ArtifactReceipt, error)
	ReportTask(ctx context.Context, caller Caller, report model.TaskReport) (*model.ReportReceipt, error)
}

// Only the scheduler can select a role to handle an inbox event.
type role interface {
	HandleInboxEvent(ctx context.Context, event model.Event) (Delivery, error)
}

type workerRole interface {
	role
	workerCommands
}

// Promote only commands to service. The role's single-event entry point
// must stay behind scheduling and session locking.
type workerCommands interface {
	GetContext(ctx context.Context, caller Caller) (*model.WorkerContext, error)
	ReadInbox(ctx context.Context, caller Caller, query model.InboxQuery) (*model.InboxResponse, error)
	SendMessage(ctx context.Context, caller Caller, requestID, text, replyTo string) (*model.MessageReceipt, error)
	ReplyToUser(ctx context.Context, caller Caller, requestID, text, replyTo string) (*model.MessageReceipt, error)

	ClaimTask(ctx context.Context, caller Caller, taskID, requestID string) (*model.TaskClaim, error)
	AddArtifact(ctx context.Context, caller Caller, file, requestID string) (*model.ArtifactReceipt, error)
	ReportTask(ctx context.Context, caller Caller, report model.TaskReport) (*model.ReportReceipt, error)
}

type Config struct {
	Client                          *auth.Client
	Store                           *store.Store
	Host                            Host
	Hooks                           Hooks
	Mode, Instance, Workspace, Home string
	Outbox                          outbox.Service
	Ready                           func() bool
	Resync                          func()
	Logger                          *slog.Logger
}

type Delivery = shared.Delivery
type Destination = managed.Destination
type Summary = shared.Summary

const (
	CooperativeNotice = shared.CooperativeNotice
	Direct            = shared.Direct
	Reminder          = shared.Reminder
	Unsupported       = shared.Unsupported
	NoDelivery        = shared.NoDelivery
)

type service struct {
	workerCommands
	router, worker            role
	client                    *auth.Client
	coordinator               managed.RouterSessions
	sessions                  sessionlock.Locks
	home, workspace, instance string
	ready                     func() bool
	host                      Host
	flushClaim                func(ctx context.Context, claim string, seq int64) error
	execution                 *execution.Executor
	logger                    *slog.Logger
	store                     *store.Store
	retries                   shared.Retries
	inventory                 inventory
}

// New gives the feed owner a cleanup function for the end of a database
// epoch or process shutdown. Ordinary reconnects keep the same execution scope.
func New(cfg Config) (Service, func()) {
	s := newService(cfg)
	return s, s.drain
}

func newService(cfg Config) *service {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	s := &service{
		client: cfg.Client, logger: cfg.Logger, store: cfg.Store,
		home: cfg.Home, workspace: cfg.Workspace, instance: cfg.Instance, ready: cfg.Ready,
		host: cfg.Host,
	}
	if cfg.Client != nil {
		cfg.Client.BindRenewals(cfg.Store, cfg.Host, s.runRenewal, cfg.Resync)
	}
	s.retries.Resync = cfg.Resync
	roles := shared.RoleConfig{
		Client: cfg.Client, Store: cfg.Store, Host: cfg.Host, Hooks: cfg.Hooks, Mode: cfg.Mode,
		Resync: cfg.Resync, Retries: &s.retries,
	}
	if cfg.Hooks != nil {
		cfg.Hooks.ConfigureIdle(cfg.Resync)
	}
	s.coordinator = managed.NewRouterSessions(cfg.Host)
	s.execution = execution.New(roles, &s.sessions)
	if cfg.Outbox != nil {
		s.flushClaim = cfg.Outbox.FlushClaim
		roles.FlushClaim = s.flushClaim
		cfg.Outbox.BindClaimAcknowledgements(s.acknowledgeClaim)
		if cfg.Hooks != nil {
			cfg.Hooks.ConfigureReplies(cfg.Outbox)
		}
	}
	s.router = newRouter(roles)
	w := newWorker(roles, s.execution, workerAccess{s}, cfg.Home)
	s.worker, s.workerCommands = w, w
	return s
}

func newRouter(cfg shared.RoleConfig) role {
	return router.New(cfg)
}

func newWorker(cfg shared.RoleConfig, executor *execution.Executor, access shared.MemberAccess, home string) workerRole {
	return worker.New(cfg, executor, access, home)
}

func (s *service) drain() {
	s.sessions.Pause()
	s.retries.Reset()
	s.inventory.reset()
}

func (s *service) RunSettlements(ctx context.Context) {
	s.execution.RunSettlements(ctx)
}

func (s *service) acknowledgeClaim(ack outbox.ClaimAck) {
	s.execution.AcknowledgeClaim(ack.Claim)
	// The original startup may already have returned while its event was in backoff.
	if ack.Retried && ack.Kind == "started" && s.retries.Resync != nil {
		s.retries.Resync()
	}
}

func (s *service) GetWorkerStatus(id string) (*model.WorkerStatus, error) {
	return s.execution.GetWorkerStatus(id)
}

// The process owner constructs a host, then hands each consumer only the
// execution, callback or device capabilities it needs.
type (
	HostConfig  = managed.Config
	HostService = managed.Service
	Host        = managed.Host
	ManagedHost = managed.ManagedHost
	WorkerHost  = managed.WorkerHost

	Hooks         = managed.Hooks
	Facts         = managed.Facts
	ReplyRecorder = managed.ReplyRecorder

	RouterCLI       = managed.RouterCLI
	WorkerCLI       = managed.WorkerCLI
	DeviceControl   = managed.DeviceControl
	CommandApproval = managed.CommandApproval
)

var ErrStalePolicy = managed.ErrStalePolicy

func NewHost(ctx context.Context, cfg HostConfig) HostService {
	return managed.New(ctx, cfg)
}
