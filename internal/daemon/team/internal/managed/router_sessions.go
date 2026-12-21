package managed

import (
	"context"
	"errors"
	"sync"
	"time"

	"connie/internal/daemon/model"
)

// routerSessions owns the retry window for reopening a native thread.
type routerSessions struct {
	Host    Host
	retryAt sync.Map
}

// Inspect never starts a new thread. A recovery grant is requested only when
// the original execution is unavailable and the caller authorized a resume.
func (c *routerSessions) Inspect(ctx context.Context, spec model.Spec, thread string, authorize func(ctx context.Context) (string, error)) (Evidence, error) {
	proof, err := c.Host.Reconcile(ctx, spec)
	if !errors.Is(err, ErrUnavailable) || authorize == nil {
		return proof, err
	}
	rt, ok := c.Host.(RouterResumer)
	deadlineValue, _ := c.retryAt.Load(spec.Claim)
	retryAt, _ := deadlineValue.(time.Time)
	if !ok || time.Now().Before(retryAt) {
		return Evidence{}, ErrUnavailable
	}
	c.retryAt.Store(spec.Claim, time.Now().Add(10*time.Second))
	deadline, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	token, err := authorize(deadline)
	if err != nil {
		return Evidence{}, err
	}
	spec.Credential = token
	proof, err = rt.ResumeRouter(deadline, spec, thread)
	if err == nil {
		c.retryAt.Delete(spec.Claim)
	}
	return proof, err
}

func (c *routerSessions) Retire(spec model.Spec) {
	c.retryAt.Delete(spec.Claim)
	if rt, ok := c.Host.(RouterRetirer); ok {
		rt.RetireRouter(spec)
	}
}
