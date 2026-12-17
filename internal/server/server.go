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
	"syscall"
	"time"

	"connie/internal/pkg/slogx"
	"connie/internal/pkg/wirejson"
	"connie/internal/server/handler"
	"connie/internal/server/handler/space"
	"connie/web"
)

type WorkbenchSessions func(ctx context.Context, space, session string) (wirejson.Object, string)
type WorkbenchRouterApproval func(ctx context.Context, space string, body wirejson.Object) (wirejson.Object, int)

type WorkbenchRequest = handler.WorkbenchRequest

type WorkbenchLogin func(ctx context.Context, session string, req WorkbenchRequest) (wirejson.Object, int)
type Workbench struct {
	Sessions  func(generation string) WorkbenchSessions
	Approvals func(generation string) WorkbenchRouterApproval
	Login     func(generation string) WorkbenchLogin
}

func Run(args []string, wb Workbench) int {
	if handled, code := managementUtility(args); handled {
		return code
	}
	logger := slogx.NewJSONLogger(nil)
	if path := os.Getenv("CONNIE_MANAGED_LOG"); path != "" && os.Getenv("CONNIE_MANAGED_INSTANCE") != "" {
		logger = slogx.NewJSONLogger(&slogx.ManagedLog{Path: path})
	}
	if reason := run(args, logger, wb); reason != "" {
		slogx.Emit(logger, slog.LevelError, "server", "process.failed", "reason", reason)
		return 1
	}
	return 0
}

func run(args []string, logger *slog.Logger, wb Workbench) string {
	flags := flag.NewFlagSet("connie server", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listen := flags.String("listen", "", "HTTP listen address")
	db := flags.String("db", "", "SQLite database path")
	artifacts := flags.String("artifacts", "", "artifact storage directory")
	messageAttachments := flags.String("message-attachments", "", "message attachment storage directory (required)")
	config := flags.String("config", "", "server config JSON path")
	imConfigDir := flags.String("im-config-dir", "", "directory containing private IM adapter configuration")
	generation := flags.String("managed-generation", "", "managed startup identifier")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(os.Stdout)
			flags.Usage()
			return ""
		}
		return "arguments"
	}
	if flags.NArg() != 0 || *listen == "" || *db == "" || *artifacts == "" || *messageAttachments == "" || *config == "" {
		return "arguments"
	}
	instanceKey := os.Getenv("CONNIE_MANAGED_INSTANCE")
	if instanceKey != "" {
		var gate [1]byte
		if !handler.ValidManagedChallenge(instanceKey) || !handler.ValidManagedChallenge(*generation) {
			return "instance_key"
		}
		syscall.Umask(0077)
		if _, err := io.ReadFull(os.Stdin, gate[:]); err != nil || gate[0] != 1 {
			return "startup_cancelled"
		}
	}
	raw, err := os.ReadFile(*config)
	if err != nil {
		return "config_read"
	}
	cfg, err := handler.ParseConfig(raw)
	if err != nil {
		return "config_invalid"
	}
	opts := handler.Options{Logger: logger, IMProviders: imProviders(*imConfigDir, *config, *db, instanceKey != "", logger)}
	if instanceKey != "" && wb.Sessions != nil {
		opts.WorkbenchSessions = wb.Sessions(*generation)
	}
	if instanceKey != "" && wb.Approvals != nil {
		opts.WorkbenchRouterApproval = wb.Approvals(*generation)
	}
	if instanceKey != "" && wb.Login != nil {
		opts.WorkbenchLogin = wb.Login(*generation)
	}
	app, err := handler.Open(cfg, *db, *artifacts, *messageAttachments, opts)
	if err != nil {
		return "server_open"
	}
	defer app.Close()

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return "listen"
	}
	slogx.Emit(logger, slog.LevelInfo, "server", "http.listening")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	imCtx, cancelIM := context.WithCancel(ctx)
	imDone := make(chan struct{})
	go func() {
		defer close(imDone)
		app.RunIM(imCtx)
	}()
	defer func() { cancelIM(); <-imDone }()
	router := app.HTTPRouter(instanceKey, stop)
	web.RegisterAssets(router)
	httpServer := &http.Server{
		BaseContext: func(listener net.Listener) context.Context {
			return space.WorkbenchListenerContext(context.Background(), listener.Addr())
		},
		ErrorLog: stdlog.New(httpErrorLog{logger}, "", 0),
		Handler:  router, ConnContext: app.ConnContext, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 2 * time.Minute, WriteTimeout: 2 * time.Minute,
		IdleTimeout: time.Minute,
	}
	httpServer.RegisterOnShutdown(app.CloseDaemonConnections)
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

// net/http diagnostics can contain request data, network addresses or panic values.
type httpErrorLog struct{ logger *slog.Logger }

func (l httpErrorLog) Write(p []byte) (int, error) {
	slogx.Emit(l.logger, slog.LevelError, "server", "http.runtime_error", "reason", "http_server")
	return len(p), nil
}
