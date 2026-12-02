package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"connie/server/internal/daemon"
	"connie/server/internal/feishuim"
	"connie/server/internal/lifecycle"
	"connie/server/internal/privatefs"
)

func runFeishu(ctx context.Context, home, configPath string) error {
	instance, err := lifecycle.Load(home)
	if err != nil || instance.Port == 0 || instance.Backend != "app-server" || instance.Mode != "real" {
		return errors.New("Feishu requires a local Connie instance with the app-server Router backend")
	}
	if err := instance.VerifyServer(ctx); err != nil {
		return errors.New("local Connie Server is unavailable")
	}
	if configPath == "" {
		configPath = filepath.Join(home, "config", "feishu.json")
	}
	configPath, err = filepath.Abs(configPath)
	if err != nil {
		return err
	}
	var config feishuim.Config
	if err := privatefs.ReadJSON(configPath, &config); err != nil {
		return fmt.Errorf("cannot read private Feishu configuration %s: %w", configPath, err)
	}
	secret := strings.TrimSpace(os.Getenv("CONNIE_FEISHU_APP_SECRET"))
	if secret == "" {
		secret, err = loadFeishuSecret(filepath.Join(home, "config", "feishu-secret"))
		if err != nil {
			return fmt.Errorf("cannot read private Feishu app secret: %w", err)
		}
	}
	token := os.Getenv("CONNIE_USER_TOKEN")
	if token == "" {
		identity, err := daemon.ReadIdentity(home)
		if err != nil {
			return errors.New("local Connie user identity is unavailable")
		}
		token = identity.User
	}
	return feishuim.Run(ctx, config, home, instance.Origin(), token, secret, slog.New(slog.NewTextHandler(os.Stderr, nil)))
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
