package logs

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"connie/internal/infra/slogx"
)

var ErrHomeUnavailable = errors.New("log directory unavailable")

type Options struct {
	Component string
	Tail      int
	Follow    bool
}

func Read(ctx context.Context, opts Options, emit func(entry slogx.LogEntry) error) ([]slogx.LogEntry, error) {
	home, present := os.LookupEnv("CONNIE_HOME")
	if !present {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return nil, ErrHomeUnavailable
		}
		home = filepath.Join(userHome, ".connie")
	}
	if home == "" {
		return nil, ErrHomeUnavailable
	}
	return slogx.ReadLogs(ctx, home, opts.Component, opts.Tail, opts.Follow, emit)
}
