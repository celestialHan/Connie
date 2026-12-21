package server

import (
	"context"
	"errors"
	"flag"
	"io"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"connie/internal/infra/jsonx"
	"connie/internal/infra/privatefs"
	"connie/internal/infra/slogx"
	"connie/internal/protocol"
	"connie/internal/protocol/devicerpc"
	"connie/internal/server/handler"
	"connie/internal/server/handler/im"
	"connie/internal/server/handler/member"
	"connie/internal/server/handler/message"
	"connie/internal/server/model"
	"connie/internal/server/service/auth"
	"connie/internal/server/service/coordination"
	imservice "connie/internal/server/service/im"
	"connie/internal/server/service/push"
	"connie/web"
)

func Run(args []string) int {
	logger := slogx.NewJSONLogger(nil)
	if path := os.Getenv("CONNIE_MANAGED_LOG"); path != "" && os.Getenv("CONNIE_MANAGED_INSTANCE") != "" {
		logger = slogx.NewJSONLogger(&slogx.ManagedLog{Path: path})
	}
	if reason := run(args, logger); reason != "" {
		slogx.Emit(logger, slog.LevelError, "server", "process.failed", "reason", reason)
		return 1
	}
	return 0
}

func run(args []string, logger *slog.Logger) string {
	cfg, reason := parseArgs(args)
	if cfg == nil {
		return reason
	}
	opts := Options{
		Logger:      logger,
		IMProviders: im.NewProviders(cfg.imConfigDir, cfg.configPath, cfg.db, cfg.instanceKey != "", logger),
	}
	lock, reason := cfg.configureWorkbench(&opts)
	if reason != "" {
		return reason
	}
	if lock != nil {
		defer lock.Close()
	}
	app, err := Open(cfg.registry, cfg.db, cfg.messageAttachments, opts)
	if err != nil {
		return "server_open"
	}
	defer app.Close()

	ln, err := net.Listen("tcp", cfg.listen)
	if err != nil {
		return "listen"
	}
	slogx.Emit(logger, slog.LevelInfo, "server", "http.listening")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var providers sync.WaitGroup
	defer providers.Wait()
	defer stop()
	for _, provider := range opts.IMProviders {
		providers.Go(func() { provider.Run(ctx, app.IMSource) })
	}

	httpServer := app.newHTTPServer(cfg.instanceKey, stop)
	exited := make(chan error, 1)
	go func() { exited <- httpServer.Serve(ln) }()
	select {
	case <-exited:
		return "serve"
	case <-ctx.Done():
		deadline, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(deadline); err != nil {
			_ = httpServer.Close()
			return "shutdown"
		}
		if err := <-exited; !errors.Is(err, http.ErrServerClosed) {
			return "serve"
		}
		return ""
	}
}

type Options struct {
	Logger                 *slog.Logger
	Now                    func() time.Time
	FeishuApps             map[string]model.FeishuApp
	FeishuConfirmations    model.FeishuConfirmationResolver
	FeishuTargetRegistered func(executor, agent string) bool
	IMProviders            []model.IMProvider
	Device                 *devicerpc.Pairing
	Owner                  auth.Service
}

// Server owns the resources shared by the HTTP API and IM adapters.
type Server struct {
	handler.API
	model.IMSource
	Push         push.Service
	VerifyFeishu func(appID string, r *http.Request) (model.FeishuDelivery, error)
	coord        coordination.Service
	embedded     func() http.Handler
}

// Open starts an in-process server without exposing process controls.
func Open(registry coordination.Registry, dbPath, messageAttachments string, opts Options) (_ *Server, openErr error) {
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
	if registry == nil || dbPath == "" || messageAttachments == "" {
		return nil, errors.New("server config and paths required")
	}
	if opts.Device != nil && (!coordination.NewRules().OwnsDevice(registry, opts.Device.Daemon) || opts.Device.Google != (opts.Owner != nil)) {
		return nil, errors.New("invalid workbench device or owner")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &Server{}
	s.Logger = logger
	s.Push = push.New(opts.Now)
	var err error
	s.coord, stage, err = coordination.Open(dbPath, messageAttachments, opts.Device != nil, coordination.Dependencies{
		Registry: registry, Projects: imservice.NewProjects(opts.IMProviders),
		Feishu: imservice.Config{Apps: opts.FeishuApps, Confirmations: opts.FeishuConfirmations, Registered: opts.FeishuTargetRegistered},
		Now:    opts.Now, Push: s.Push,
		Log: s.LogRequest,
	})
	if err != nil {
		return nil, err
	}

	s.ServerEpoch = s.coord.Epoch()
	s.Execute = s.coord.HandleRequest
	s.Images = message.ImageHandler{Service: s.coord}
	s.Daemon = member.NewConnector(opts.Device, s.coord, s.Push)
	s.IMSource = s.coord
	if opts.Owner != nil {
		s.Login = opts.Owner.Handle
	}
	if pair := opts.Device; pair != nil {
		s.Device = func(ctx context.Context, req devicerpc.Request) (model.Object, int) {
			return s.Push.Call(ctx, pair.Daemon, req)
		}
	}
	s.VerifyFeishu = im.Handler{HTTP: &s.API, Service: s.coord.Feishu()}.Verify
	s.embedded = sync.OnceValue(func() http.Handler { return s.API.NewRouter(nil) })
	slogx.Emit(logger, slog.LevelInfo, "server", "server.ready")
	return s, nil
}

// ServeHTTP serves only collaboration routes, even when this server also has a listener.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.embedded().ServeHTTP(w, r)
}

func (s *Server) Close() error {
	s.Push.Shutdown()
	err := s.coord.Close()
	if err != nil {
		s.Log(slog.LevelError, "sqlite.close_failed", model.LogLink{}, "reason", "close")
	} else {
		s.Log(slog.LevelInfo, "server.closed", model.LogLink{})
	}
	return err
}

type startupConfig struct {
	listen, db, messageAttachments         string
	configPath, imConfigDir, workbenchHome string
	instanceKey, generation                string
	registry                               coordination.Registry
}

func parseArgs(args []string) (*startupConfig, string) {
	var cfg startupConfig
	flags := flag.NewFlagSet("connie server", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&cfg.listen, "listen", "", "HTTP listen address")
	flags.StringVar(&cfg.db, "db", "", "SQLite database path")
	flags.StringVar(&cfg.messageAttachments, "message-attachments", "", "message attachment storage directory (required)")
	flags.StringVar(&cfg.configPath, "config", "", "server config JSON path")
	flags.StringVar(&cfg.imConfigDir, "im-config-dir", "", "directory containing private IM adapter configuration")
	flags.StringVar(&cfg.workbenchHome, "workbench-home", "", "private Server home for a paired workbench")
	flags.StringVar(&cfg.generation, "managed-generation", "", "managed startup identifier")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(os.Stdout)
			flags.Usage()
			return nil, ""
		}
		return nil, "arguments"
	}
	if flags.NArg() != 0 || cfg.listen == "" || cfg.db == "" || cfg.messageAttachments == "" || cfg.configPath == "" {
		return nil, "arguments"
	}
	cfg.instanceKey = os.Getenv("CONNIE_MANAGED_INSTANCE")
	if cfg.instanceKey != "" {
		var gate [1]byte
		if !protocol.ValidHash(cfg.instanceKey) || !protocol.ValidHash(cfg.generation) {
			return nil, "instance_key"
		}
		syscall.Umask(0077)
		if _, err := io.ReadFull(os.Stdin, gate[:]); err != nil || gate[0] != 1 {
			return nil, "startup_cancelled"
		}
	}
	raw, err := os.ReadFile(cfg.configPath)
	if err != nil {
		return nil, "config_read"
	}
	cfg.registry, err = ParseConfig(raw)
	if err != nil {
		return nil, "config_invalid"
	}
	if cfg.instanceKey != "" {
		cfg.workbenchHome = os.Getenv("CONNIE_HOME")
		if cfg.workbenchHome == "" {
			return nil, "workbench_home"
		}
	}
	return &cfg, ""
}

// ParseConfig validates the entire startup registry before any data is opened.
func ParseConfig(raw []byte) (coordination.Registry, error) {
	v, err := protocol.DecodeJSON(raw)
	o, ok := v.(model.Object)
	if err != nil || !ok {
		return nil, errors.New("invalid server config")
	}
	// Older managed instances wrote these disabled defaults alongside their credentials.
	if jsonx.Has(o, "mock") {
		credentials := o["collab_credentials"]
		delete(o, "collab_credentials")
		if !protocol.EqualJSON(o, model.Object{
			"mock": false, "fixture_bearer": "disabled", "executors": []any{},
			"mock_sources": []any{}, "artifact_media_types": []string{"text/plain"},
		}) {
			return nil, errors.New("unsupported legacy server config")
		}
		o = model.Object{"collab_credentials": credentials}
	}
	if !jsonx.Shape(o, map[string]jsonx.Rule{"collab_credentials": jsonx.Array(coordination.NewRules().Registration)}, nil) {
		return nil, errors.New("invalid server config")
	}
	registry := make(coordination.Registry)
	for _, entry := range jsonx.List(o, "collab_credentials") {
		reg := entry.(model.Object)
		key := jsonx.Str(reg, "bearer_hash")
		if registry[key] != nil {
			return nil, errors.New("duplicate collaboration credential")
		}
		delete(reg, "bearer_hash")
		registry[key] = reg
	}
	return registry, nil
}

func (cfg *startupConfig) configureWorkbench(opts *Options) (*os.File, string) {
	if cfg.workbenchHome == "" {
		return nil, ""
	}
	device, err := devicerpc.Load(cfg.workbenchHome)
	if err != nil {
		return nil, "workbench_device"
	}
	lock, err := privatefs.Lock(filepath.Join(cfg.workbenchHome, "config", "workbench.lock"), false)
	if err != nil {
		return nil, "workbench_lock"
	}
	owner, err := auth.OpenGoogle(cfg.workbenchHome)
	if err != nil {
		lock.Close()
		return nil, "workbench_login"
	}
	opts.Device, opts.Owner = device, owner
	return lock, ""
}

func (s *Server) newHTTPServer(key string, stop func()) *http.Server {
	router := s.API.NewRouter(&handler.ListenerConfig{
		CheckHealth: s.coord.CheckHealth,
		InstanceKey: key,
		Stop:        stop,
	})
	web.RegisterAssets(router)

	httpServer := &http.Server{
		BaseContext: func(listener net.Listener) context.Context {
			return handler.ListenerContext(context.Background(), listener.Addr())
		},
		ErrorLog:          stdlog.New(httpErrorLog{s.Logger}, "", 0),
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       time.Minute,
	}
	httpServer.RegisterOnShutdown(s.Push.Shutdown)
	return httpServer
}

// net/http diagnostics can contain request data, network addresses or panic values.
type httpErrorLog struct{ logger *slog.Logger }

func (l httpErrorLog) Write(p []byte) (int, error) {
	slogx.Emit(l.logger, slog.LevelError, "server", "http.runtime_error", "reason", "http_server")
	return len(p), nil
}
