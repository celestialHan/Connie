package app

import (
	"log/slog"
	"path/filepath"

	"connie/server/internal/feishuim"
	"connie/server/internal/im"
)

func imProviders(configDir, serverConfig, db string, managed bool, logger *slog.Logger) []im.Provider {
	journal, lock := db+".feishu-im", db+".feishu.lock"
	if managed {
		if configDir == "" {
			configDir = filepath.Dir(serverConfig)
		}
		home := filepath.Dir(filepath.Dir(serverConfig))
		journal, lock = filepath.Join(home, "data", "feishu-im.db"), filepath.Join(home, "run", "feishu-im.lock")
	}
	return []im.Provider{feishuim.NewProvider(configDir, journal, lock, logger)}
}
