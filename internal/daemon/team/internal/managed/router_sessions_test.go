package managed

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/model"
)

type unavailableCoordinator struct {
	Host
	attempts int
}

func (h *unavailableCoordinator) Reconcile(ctx context.Context, spec model.Spec) (Evidence, error) {
	return Evidence{}, ErrUnavailable
}

func (h *unavailableCoordinator) ResumeRouter(ctx context.Context, spec model.Spec, thread string) (Evidence, error) {
	h.attempts++
	if spec.Credential != "grant" || thread != "original" {
		return Evidence{}, ErrBinding
	}
	return Evidence{}, ErrUnavailable
}

func TestRouterResumeRequiresAuthorizationAndBacksOffPerClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &unavailableCoordinator{}
		sessions := NewRouterSessions(host)
		requests := 0
		grant := func(ctx context.Context) (string, error) {
			requests++
			return "grant", nil
		}
		check := func(claim string, authorize func(ctx context.Context) (string, error), want int) {
			t.Helper()
			spec := model.Spec{Space: "project", Claim: claim, Session: "session"}
			_, err := sessions.Inspect(t.Context(), spec, "original", authorize)
			if err != ErrUnavailable || requests != want || host.attempts != want {
				t.Fatalf("claim %s: grants=%d attempts=%d want=%d err=%v", claim, requests, host.attempts, want, err)
			}
		}
		check("first", nil, 0)
		check("first", grant, 1)
		check("first", grant, 1)
		check("second", grant, 2)
		time.Sleep(10 * time.Second)
		check("first", grant, 3)
	})
}
