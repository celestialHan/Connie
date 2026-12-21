// Package worker implements Worker messaging and task collaboration.
package worker

import (
	"connie/internal/daemon/team/internal/execution"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/daemon/team/internal/shared"
)

type object = map[string]any

type Worker struct {
	resources shared.Resources
	members   shared.MemberAccess
	home      string
	executor  *execution.Executor
	host      managed.Host
	resync    func()
}

func New(cfg shared.RoleConfig, executor *execution.Executor, access shared.MemberAccess, home string) *Worker {
	return &Worker{
		resources: shared.Resources{Client: cfg.Client, Store: cfg.Store},
		members:   access, home: home,
		executor: executor, host: cfg.Host, resync: cfg.Resync,
	}
}
