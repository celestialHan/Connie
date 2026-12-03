package server

import (
	"log/slog"
	"path/filepath"

	"connie/internal/server/handler/im/feishuim"
	"connie/internal/server/model"
)

func imProviders(configDir, serverConfig, db string, managed bool, logger *slog.Logger) []model.IMProvider {
	journal, lock := db+".feishu-im", db+".feishu.lock"
	if managed {
		if configDir == "" {
			configDir = filepath.Dir(serverConfig)
		}
		home := filepath.Dir(filepath.Dir(serverConfig))
		journal, lock = filepath.Join(home, "data", "feishu-im.db"), filepath.Join(home, "run", "feishu-im.lock")
	}
	return []model.IMProvider{feishuim.NewProvider(configDir, journal, lock, logger)}
}
