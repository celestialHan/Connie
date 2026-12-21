package managed_test

import (
	"context"
	"testing"

	"connie/internal/daemon/model"
	"connie/internal/daemon/team/internal/managed"
)

func TestHostExposesOnlyRequestedCapabilities(t *testing.T) {
	service := managed.New(t.Context(), managed.Config{Mock: true})
	t.Cleanup(service.Close)
	host := service.GetHost()
	if host.Probe().State != "ready" {
		t.Fatal("mock execution host is unavailable")
	}
	if _, ok := host.(managed.DeviceControl); ok {
		t.Fatal("execution host can decide approvals")
	}
	if _, ok := host.(managed.Service); ok {
		t.Fatal("execution host can control the host lifecycle")
	}
	if _, ok := service.GetHooks().(managed.Host); ok {
		t.Fatal("callback registration can start executions")
	}
	control := service.GetDeviceControl()
	if _, ok := control.(managed.Host); ok {
		t.Fatal("device management can start executions")
	}
	if _, ok := control.Profiles().(interface {
		Launch(ctx context.Context, spec model.Spec) (managed.Evidence, error)
	}); ok {
		t.Fatal("profiles can launch executions")
	}
}
