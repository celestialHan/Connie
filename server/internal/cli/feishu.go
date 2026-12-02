package cli

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"connie/server/internal/daemon"
	"connie/server/internal/feishuim"
	"connie/server/internal/lifecycle"
	"connie/server/internal/privatefs"
	"connie/server/pkg/log"
)

func runFeishu(ctx context.Context, home, configPath string) string {
	instance, err := lifecycle.Load(home)
	if err != nil || instance.Port == 0 || instance.Backend != "app-server" || instance.Mode != "real" {
		return "feishu_instance_unavailable"
	}
	if err := instance.VerifyServer(ctx); err != nil {
		return "server_unavailable"
	}
	runDir := filepath.Join(home, "run")
	if err := privatefs.CheckDirectory(runDir); err != nil {
		return "feishu_lock_unavailable"
	}
	lock, err := privatefs.Lock(filepath.Join(runDir, "feishu-im.lock"), false)
	if errors.Is(err, privatefs.ErrLocked) {
		return "feishu_already_running"
	}
	if err != nil {
		return "feishu_lock_unavailable"
	}
	defer lock.Close()
	logDir := filepath.Join(home, "logs")
	if err := privatefs.CheckDirectory(logDir); err != nil {
		return "logs_unavailable"
	}
	writer := &log.ManagedLog{Path: filepath.Join(logDir, "feishu.log")}
	if _, err := writer.Write(nil); err != nil {
		return "logs_unavailable"
	}
	logger := log.NewJSONLogger(writer)
	fail := func(reason string) string {
		log.Emit(logger, slog.LevelError, "feishu", "feishu.start_failed", "reason", reason)
		return "feishu_unavailable"
	}
	if configPath == "" {
		configPath = filepath.Join(home, "config", "feishu.json")
	}
	configPath, err = filepath.Abs(configPath)
	if err != nil {
		return fail("config_read")
	}
	var config feishuim.Config
	if err := privatefs.ReadJSON(configPath, &config); err != nil {
		return fail("config_read")
	}
	secret := strings.TrimSpace(os.Getenv("CONNIE_FEISHU_APP_SECRET"))
	if secret == "" {
		secret, err = loadFeishuSecret(filepath.Join(home, "config", "feishu-secret"))
		if err != nil {
			return fail("app_secret_unavailable")
		}
	}
	token := os.Getenv("CONNIE_USER_TOKEN")
	if token == "" {
		identity, err := daemon.ReadIdentity(home)
		if err != nil {
			return fail("user_credential_unavailable")
		}
		token = identity.User
	}
	if err := feishuim.Run(ctx, config, home, instance.Origin(), token, secret, logger); err != nil {
		return "feishu_unavailable"
	}
	return ""
}

func loadFeishuSecret(path string) (string, error) {
	if err := privatefs.CheckDirectory(filepath.Dir(path)); err != nil {
		return "", err
	}
	f, err := privatefs.Open(path, os.O_RDONLY, false)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1025))
	if err != nil {
		return "", err
	}
	if len(data) > 1024 || strings.TrimSpace(string(data)) == "" {
		return "", errors.New("invalid app secret")
	}
	return strings.TrimSpace(string(data)), nil
}
