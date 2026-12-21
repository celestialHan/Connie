// Package daemon manages the lifetime of the local Connie process.
package daemon

import (
	"context"
	"path/filepath"

	"connie/internal/daemon/engine"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/identity"
	"connie/internal/infra/privatefs"
	"connie/internal/infra/slogx"
	"connie/internal/serverapi"
)

func Run(ctx context.Context, home, origin, socket, instance string, mock bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	managedIdentity, err := identity.Read(home)
	if err != nil {
		return err
	}
	runDir := filepath.Join(home, "run")
	if err := privatefs.CheckDirectory(runDir); err != nil {
		return err
	}
	lock, err := privatefs.Lock(filepath.Join(runDir, "go-daemon.lock"), false)
	if err != nil {
		return err
	}
	defer lock.Close()
	db, err := store.Open(filepath.Join(home, "data", "daemon.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	client, err := serverapi.New(origin)
	if err != nil {
		return err
	}
	workspace := filepath.Join(home, "data", "workspace")
	host := team.NewHost(ctx, team.HostConfig{
		RouterHome:   filepath.Join(home, "router-home"),
		RouterWork:   filepath.Join(home, "router-work"),
		WorkerHome:   filepath.Join(home, "worker-home"),
		Workspace:    workspace,
		ServerOrigin: client.Origin(),
		AgentSocket:  socket,
		Mock:         mock,
	})
	defer host.Close()
	logger := slogx.NewJSONLogger(&slogx.ManagedLog{Path: filepath.Join(home, "logs", "daemon.log")})
	e, err := engine.New(engine.Config{
		Home:        home,
		Workspace:   workspace,
		Socket:      socket,
		Instance:    instance,
		Identity:    managedIdentity,
		Store:       db,
		Client:      client,
		HostService: host,
		Logger:      logger,
		Stop:        cancel,
	})
	if err != nil {
		return err
	}
	return e.Run(ctx)
}
