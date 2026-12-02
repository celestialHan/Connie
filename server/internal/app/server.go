package app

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
	"syscall"
	"time"

	"connie/server"
	"connie/server/internal/feishuim"
	"connie/server/pkg/log"
	"connie/web"
)

func Run(args []string) int {
	if handled, code := managementUtility(args); handled {
		return code
	}
	logger := log.NewJSONLogger(nil)
	if path := os.Getenv("CONNIE_MANAGED_LOG"); path != "" && os.Getenv("CONNIE_MANAGED_INSTANCE") != "" {
		logger = log.NewJSONLogger(&log.ManagedLog{Path: path})
	}
	if reason := run(args, logger); reason != "" {
		log.Emit(logger, slog.LevelError, "server", "process.failed", "reason", reason)
		return 1
	}
	return 0
}

func run(args []string, logger *slog.Logger) string {
	flags := flag.NewFlagSet("connie server", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listen := flags.String("listen", "", "HTTP listen address")
	db := flags.String("db", "", "SQLite database path")
	artifacts := flags.String("artifacts", "", "artifact storage directory")
	config := flags.String("config", "", "server config JSON path")
	feishuBots := flags.String("feishu-bots", "", "private Feishu bot registry JSON path")
	generation := flags.String("managed-generation", "", "managed startup identifier")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(os.Stdout)
			flags.Usage()
			return ""
		}
		return "arguments"
	}
	if flags.NArg() != 0 || *listen == "" || *db == "" || *artifacts == "" || *config == "" {
		return "arguments"
	}
	instanceKey := os.Getenv("CONNIE_MANAGED_INSTANCE")
	if instanceKey != "" {
		var gate [1]byte
		if !challengePattern.MatchString(instanceKey) || !challengePattern.MatchString(*generation) {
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
	cfg, err := server.ParseConfig(raw)
	if err != nil {
		return "config_invalid"
	}
	profiles, catalog := serverFeishuProfiles(*feishuBots, *config, instanceKey != "", logger)
	app, err := server.Open(cfg, *db, *artifacts, server.Options{Logger: logger, FeishuBots: catalog})
	if err != nil {
		return "server_open"
	}
	defer app.Close()

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return "listen"
	}
	log.Emit(logger, slog.LevelInfo, "server", "http.listening")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(profiles) != 0 {
		feishuCtx, cancel := context.WithCancel(ctx)
		journalPath, lockPath := *db+".feishu-im", *db+".feishu.lock"
		var logPath string
		if instanceKey != "" {
			home := filepath.Dir(filepath.Dir(*config))
			journalPath, lockPath = filepath.Join(home, "data", "feishu-im.db"), filepath.Join(home, "run", "feishu-im.lock")
			logPath = filepath.Join(home, "logs", "feishu.log")
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			feishuim.RunManaged(feishuCtx, app, profiles, journalPath, lockPath, logPath, logger)
		}()
		defer func() { cancel(); <-done }()
	}
	httpServer := &http.Server{
		BaseContext: func(listener net.Listener) context.Context {
			return server.WorkbenchListenerContext(context.Background(), listener.Addr())
		},
		ErrorLog: stdlog.New(httpErrorLog{logger}, "", 0),
		Handler:  managedHandler(web.Handler(app), instanceKey, stop), ConnContext: app.ConnContext, ReadHeaderTimeout: 5 * time.Second,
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

func serverFeishuProfiles(path, config string, managed bool, logger *slog.Logger) ([]feishuim.BotProfile, []server.FeishuBot) {
	explicit := path != ""
	if !explicit {
		if !managed {
			return nil, nil
		}
		path = filepath.Join(filepath.Dir(config), "feishu-bots.json")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		log.Emit(logger, slog.LevelWarn, "feishu", "feishu.start_failed", "reason", "config_read")
		return nil, nil
	}
	profiles, err := feishuim.LoadBotProfiles(absolute)
	if err != nil {
		if explicit || !errors.Is(err, os.ErrNotExist) {
			log.Emit(logger, slog.LevelWarn, "feishu", "feishu.start_failed", "reason", "config_read")
		}
		return nil, nil
	}
	catalog := make([]server.FeishuBot, 0, len(profiles))
	for _, profile := range profiles {
		catalog = append(catalog, server.FeishuBot{ID: profile.AppID, Name: profile.Name, Owner: profile.Owner})
	}
	return profiles, catalog
}

// net/http diagnostics can contain request data, network addresses or panic values.
type httpErrorLog struct{ logger *slog.Logger }

func (l httpErrorLog) Write(p []byte) (int, error) {
	log.Emit(l.logger, slog.LevelError, "server", "http.runtime_error", "reason", "http_server")
	return len(p), nil
}
