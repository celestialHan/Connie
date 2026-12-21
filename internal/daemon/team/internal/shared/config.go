package shared

import (
	"context"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
)

// RoleConfig contains the execution dependencies shared by the roles.
type RoleConfig struct {
	Client     *auth.Client
	Store      *store.Store
	Host       managed.Host
	Hooks      managed.Hooks
	Mode       string
	FlushClaim func(ctx context.Context, claim string, seq int64) error
	Resync     func()
	Retries    *Retries
}
