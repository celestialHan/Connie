package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"connie/internal/pkg/slogx"
	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	mockdal "connie/internal/server/dal/mock"
	imhttp "connie/internal/server/handler/im"
	mockhttp "connie/internal/server/handler/mock"
	"connie/internal/server/httpx"
	"connie/internal/server/model"
	"connie/internal/server/service"
	imservice "connie/internal/server/service/im"
	mockservice "connie/internal/server/service/mock"
)

type Options struct {
	Logger                  *slog.Logger
	Router                  mockservice.Router
	Sender                  mockservice.Sender
	Now                     func() time.Time
	FeishuApps              map[string]FeishuApp
	FeishuConfirmations     FeishuConfirmationResolver
	Observer                *ObserverConfig
	IMProviders             []model.IMProvider
	WorkbenchSessions       func(ctx context.Context, space, session string) (Object, string)
	WorkbenchRouterApproval func(ctx context.Context, space string, body Object) (Object, int)
}
type Server struct {
	routerOnce              sync.Once
	router                  http.Handler
	serverEpoch             string
	observer                observerState
	collabHub               collabHub
	logger                  *slog.Logger
	db                      *sql.DB
	dir                     string
	messageAttachments      dal.MessageAttachments
	config                  Config
	mockRoutes              *mockhttp.Handler
	now                     func() time.Time
	feishu                  imhttp.Handler
	imProjects              imservice.Projects
	workbenchSessions       func(ctx context.Context, space, session string) (Object, string)
	workbenchRouterApproval func(ctx context.Context, space string, body Object) (Object, int)
}

func Open(cfg Config, dbPath, artifacts, messageAttachments string, opts Options) (_ *Server, openErr error) {
	logger := opts.Logger
	if logger == nil {
		logger = slogx.NewJSONLogger(nil)
	}
	slogx.Emit(logger, slog.LevelInfo, "server", "server.starting")
	stage := "config"
	defer func() {
		if openErr != nil {
			slogx.Emit(logger, slog.LevelError, "server", "server.start_failed", "reason", stage)
		}
	}()
	if cfg.agents == nil || dbPath == "" || artifacts == "" || messageAttachments == "" {
		return nil, fmt.Errorf("server config and paths required")
	}
	apps, err := imservice.CopyApps(opts.FeishuApps)
	if err != nil {
		return nil, err
	}
	db, dir, attachments, failureStage, err := dal.Open(dbPath, artifacts, messageAttachments)
	if err != nil {
		stage = failureStage
		return nil, err
	}
	s := &Server{serverEpoch: service.RandomID(), logger: logger, db: db, dir: dir, config: cfg, now: opts.Now,
		messageAttachments: attachments, workbenchSessions: opts.WorkbenchSessions, workbenchRouterApproval: opts.WorkbenchRouterApproval,
		imProjects: append(imservice.Projects(nil), opts.IMProviders...)}
	if err := s.SetObserverConfig(opts.Observer); err != nil {
		db.Close()
		return nil, err
	}
	if s.now == nil {
		s.now = time.Now
	}
	s.feishu = imhttp.Handler{Logger: logger, Service: imservice.Service{
		Apps: apps, Confirmations: opts.FeishuConfirmations, Registered: cfg.registered, Now: s.now, Transact: s.transact,
	}}
	if cfg.mock {
		router, sender := opts.Router, opts.Sender
		if router == nil {
			router = mockservice.MockRouter{}
		}
		if sender == nil {
			sender = mockservice.MockSender{}
		}
		s.mockRoutes = s.newMockRoutes(router, sender)
	}
	stage = "sqlite_initialize"
	var existing bool
	if err := s.initialize(&existing); err != nil {
		db.Close()
		return nil, err
	}
	slogx.Emit(logger, slog.LevelInfo, "server", "sqlite.ready", "existing", existing)
	if existing {
		slogx.Emit(logger, slog.LevelInfo, "server", "server.restarted")
	}
	slogx.Emit(logger, slog.LevelInfo, "server", "server.ready")
	return s, nil
}
func (s *Server) Close() error {
	s.CloseDaemonConnections()
	err := s.db.Close()
	if err != nil {
		httpx.Log(s.logger, slog.LevelError, "sqlite.close_failed", httpx.Link{}, "reason", "close")
	} else {
		httpx.Log(s.logger, slog.LevelInfo, "server.closed", httpx.Link{})
	}
	return err
}

func (s *Server) newMockRoutes(router mockservice.Router, sender mockservice.Sender) *mockhttp.Handler {
	cfg := s.config
	return &mockhttp.Handler{
		Service: &mockservice.Service{Config: mockservice.Config{Sources: cfg.sources, Seeds: cfg.seeds, Media: cfg.media, Registered: cfg.registered, TTL: cfg.ttl},
			Router: router, Sender: sender, Now: s.now, Artifacts: mockdal.Artifacts{Dir: s.dir}},
		Fixture: cfg.fixture, Executors: cfg.executors, Logger: s.logger, Transact: s.transact,
	}
}

func (s *Server) initialize(existing *bool) error {
	if err := s.probeStorage(); err != nil {
		return err
	}
	return s.transact(context.Background(), func(tx *sql.Tx) error {
		var err error
		*existing, err = dal.Initialize(tx, s.config.agents)
		if err != nil {
			return err
		}
		return dal.ResetDaemonWakeupCapabilities(tx)
	})
}

func (s *Server) probeStorage() error {
	return errors.Join(dal.ProbeWritable(s.dir), dal.ProbeWritable(s.messageAttachments.Dir))
}

func (s *Server) transactCollab(ctx context.Context, request *service.Request, apply func() error) error {
	var order uint64
	err := s.transact(ctx, func(tx *sql.Tx) error {
		request.Begin(tx, s.now().UnixMilli())
		if err := apply(); err != nil {
			return err
		}
		if request.WakeupDeclaration != nil {
			order = s.collabHub.order.Add(1)
		}
		return nil
	})
	if err == nil && request.WakeupEnabled {
		if declared := request.WakeupDeclaration; declared != nil {
			s.collabHub.declare(wirejson.Str(request.Auth, "daemon_id"), order, *declared)
		} else if request.RestoreWakeupDeclaration {
			// A replay has order zero so any fresh declaration takes precedence.
			s.collabHub.declare(wirejson.Str(request.Auth, "daemon_id"), 0, true)
		}
		for daemon := range request.WakeupTargets {
			s.collabHub.notify(daemon)
		}
	}
	return err
}

func (s *Server) transact(ctx context.Context, fn func(tx *sql.Tx) error) error {
	return dal.Transact(ctx, s.db, fn, func(stage string) {
		httpx.Log(s.logger, slog.LevelError, "sqlite.transaction_failed", httpx.RequestLink(ctx), "reason", stage)
	})
}
