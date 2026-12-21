package auth

import (
	"context"

	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
)

// CredentialHost checks the current execution before replacing its grant.
type CredentialHost interface {
	Reconcile(ctx context.Context, spec model.Spec) (model.Evidence, error)
	Refresh(ctx context.Context, spec model.Spec, token string) error
}

type taskProof interface {
	ProofHash(spec model.Spec) (string, error)
}

// RenewalService owns the schedule for one daemon. A standalone HTTP client
// can issue credentials without managing any local executions.
type RenewalService interface {
	RegisterCredential(binding model.Execution, grant Credential)
	RunRenewals(ctx context.Context)
	resetRenewals()
}

// RenewalTarget identifies the execution that needs an exclusive refresh.
type RenewalTarget struct {
	Space, Session string
	Router         bool
}

// RunRenewal runs renew synchronously under Team's execution rules.
// It returns false if the execution was not admitted.
type RunRenewal func(ctx context.Context, target RenewalTarget, renew func()) bool

func (c *Client) BindRenewals(db *store.Store, host CredentialHost, run RunRenewal, restored func()) {
	c.renewals = &renewals{
		client: c, store: db, host: host, runRenewal: run, restored: restored,
		deadlines: make(map[grantKey]*deadline), wake: make(chan struct{}, 1),
	}
}

// RegisterCredential records a committed binding. A recovered binding has no
// usable grant yet and must be checked immediately.
func (c *Client) RegisterCredential(binding model.Execution, grant Credential) {
	if c != nil && c.renewals != nil {
		c.renewals.RegisterCredential(binding, grant)
	}
}

func (c *Client) RunRenewals(ctx context.Context) {
	c.renewals.RunRenewals(ctx)
}
