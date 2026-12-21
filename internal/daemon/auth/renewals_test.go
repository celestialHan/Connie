package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
)

type renewalProbe struct{ calls atomic.Int32 }

func (h *renewalProbe) Refresh(ctx context.Context, spec model.Spec, token string) error {
	return ctx.Err()
}

func (h *renewalProbe) Reconcile(ctx context.Context, spec model.Spec) (model.Evidence, error) {
	h.calls.Add(1)
	return model.Evidence{Spec: spec, State: "running", Verified: true, Owned: true}, nil
}

func TestRenewOnlyRegisteredClaimsAtTheirDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := daemontest.Store(t)
		host := &renewalProbe{}
		var issued atomic.Int32
		client := &Client{HTTP: daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if issued.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(Credential{Token: "fresh", Expires: time.Now().Add(2 * time.Minute).UnixMilli()})
		}))}
		client.BindRenewals(db, host, func(ctx context.Context, target RenewalTarget, renew func()) bool {
			if target != (RenewalTarget{Space: "s", Session: "router", Router: true}) {
				t.Errorf("unexpected renewal target: %+v", target)
				return false
			}
			renew()
			return true
		}, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); synctest.Wait() }()
		go client.RunRenewals(ctx)
		router := model.Execution{ID: "s", Space: "s", State: "running", Spec: model.Spec{Session: "router", Claim: "claim"}}
		task := model.Execution{ID: "task", Space: "s", State: "running", Spec: model.Spec{Task: "task", Session: "worker", Claim: "other"}}
		if err := db.SaveExecution(store.Router, router); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveExecution(store.Queue, task); err != nil {
			t.Fatal(err)
		}
		advance := func(delay time.Duration, want int) {
			t.Helper()
			time.Sleep(delay)
			synctest.Wait()
			if got := host.calls.Load(); int(got) != want || int(issued.Load()) != want {
				t.Fatalf("host calls=%d, issued=%d, want %d", got, issued.Load(), want)
			}
		}
		advance(time.Hour, 0)
		client.RegisterCredential(router, Credential{Token: "long", Expires: time.Now().Add(time.Hour).UnixMilli()})
		synctest.Wait()
		grant := Credential{Token: "initial", Expires: time.Now().Add(2 * time.Minute).UnixMilli()}
		client.RegisterCredential(router, grant)
		client.RegisterCredential(router, grant)
		advance(59*time.Second, 0)
		advance(time.Second, 1)
		advance(3*time.Second, 2)
		advance(time.Minute, 3)
		router.Claim = "replacement"
		if err := db.SaveExecution(store.Router, router); err != nil {
			t.Fatal(err)
		}
		advance(time.Hour, 3)
		client.RegisterCredential(router, Credential{})
		synctest.Wait()
		if issued.Load() != 4 {
			t.Fatal("recovered execution did not receive an immediate credential")
		}
		client.InvalidateCredentials()
		advance(time.Hour, 4)
	})
}

// A denied refresh must not leave a phantom in-flight deadline that
// suppresses registration of the same execution after recovery.
func TestDeniedRenewalAllowsReregistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var client Client
		attempts := 0
		client.BindRenewals(nil, nil, func(ctx context.Context, target RenewalTarget, renew func()) bool {
			attempts++
			return false
		}, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); synctest.Wait() }()
		go client.RunRenewals(ctx)
		binding := model.Execution{ID: "task", Space: "s", State: "running", Spec: model.Spec{Task: "task", Session: "worker", Claim: "claim"}}
		for want := 1; want <= 2; want++ {
			client.RegisterCredential(binding, Credential{})
			synctest.Wait()
			if attempts != want {
				t.Fatalf("got %d renewal attempts, want %d", attempts, want)
			}
		}
	})
}
