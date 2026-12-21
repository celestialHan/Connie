package team

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/serverapi"
)

type spawnHost struct {
	ManagedHost
	launches int
}

func (h *spawnHost) Probe() runtime.Capabilities {
	caps := h.ManagedHost.Probe()
	caps.BackgroundSpawn = true
	return caps
}

func (h *spawnHost) WithinWorkspace(path string) bool { return path == "/workspace" }

func (h *spawnHost) Launch(ctx context.Context, spec model.Spec) (model.Evidence, error) {
	h.launches++
	return model.Evidence{}, runtime.ErrUnavailable
}

func approvedSpawnWork(cwd string, expires time.Time) model.Event {
	item := model.Event{
		Kind: "spawn", ID: "work-a", Spawn: "spawn-a", Daemon: "daemon-a", Space: "space-a",
		Role: "reviewer", CWD: cwd, AgentType: "codex", Reason: "review",
		State: "approved", LaunchState: "not_started", Ticket: strings.Repeat("a", 64),
		Expiry: expires.UnixMilli(),
	}
	item.Binding = spawnApproval(item).ComputeBindingHash()
	return item
}

func TestSpawnRejectsInvalidApprovalBeforeClaim(t *testing.T) {
	rt := NewHost(t.Context(), HostConfig{Mock: true})
	defer rt.Close()
	h := &spawnHost{ManagedHost: rt.GetHost()}
	unexpected := daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid spawn reached %s", r.URL.Path)
		w.WriteHeader(http.StatusForbidden)
	}))
	now := time.Now()
	valid := approvedSpawnWork("/workspace", now.Add(time.Minute))
	d := &service{client: &auth.Client{HTTP: unexpected, ID: valid.Daemon}, store: daemontest.Store(t), host: h}
	pending, claimed, missing, changed := valid, valid, valid, valid
	pending.State = "pending"
	claimed.LaunchState = "claimed"
	missing.Ticket = ""
	changed.Role = "other"
	// Recompute the binding so the agent-type check alone must reject these.
	withType := func(name string) model.Event {
		item := valid
		item.AgentType = name
		item.Binding = spawnApproval(item).ComputeBindingHash()
		return item
	}
	for name, item := range map[string]model.Event{
		"implicit type":     withType(""),
		"discovery only":    withType("claude_code"),
		"pending":           pending,
		"already claimed":   claimed,
		"missing ticket":    missing,
		"changed role":      changed,
		"expired":           approvedSpawnWork(valid.CWD, now.Add(-time.Minute)),
		"outside workspace": approvedSpawnWork("/other", now.Add(time.Minute)),
	} {
		t.Run(name, func(t *testing.T) {
			if err := d.launchWorker(t.Context(), item); err != nil || h.launches != 0 {
				t.Fatalf("invalid approval: %d launches, %v", h.launches, err)
			}
		})
	}
}

func TestSpawnRequiresMatchingGrantBeforeLaunch(t *testing.T) {
	for _, tc := range []struct{ outcome, claim string }{
		{"already_consumed", "claim-a"},
		{"granted", "different-claim"},
	} {
		t.Run(tc.outcome+"/"+tc.claim, func(t *testing.T) {
			rt := NewHost(t.Context(), HostConfig{Mock: true})
			defer rt.Close()
			h := &spawnHost{ManagedHost: rt.GetHost()}
			item := approvedSpawnWork("/workspace", time.Now().Add(time.Minute))
			api := daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case serverapi.Route("claims"):
					claim := item
					claim.State, claim.Claim = "claimed", "claim-a"
					json.NewEncoder(w).Encode(claim)
				case serverapi.Route("spawns", item.Spawn, "consume"):
					json.NewEncoder(w).Encode(object{
						"spawn_id": item.Spawn, "claim_id": tc.claim, "launch_id": "launch-a",
						"grant_outcome": tc.outcome, "launch_state": "claimed",
					})
				default:
					t.Errorf("unexpected request to %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			d := &service{client: &auth.Client{HTTP: api, ID: item.Daemon}, store: daemontest.Store(t), host: h, instance: "instance-a"}
			if err := d.launchWorker(t.Context(), item); err != nil {
				t.Fatal(err)
			}
			launch, found, err := d.store.GetExecution(store.Launch, item.Spawn)
			if err != nil || !found || launch.State != "unknown" || h.launches != 0 {
				t.Fatalf("unconfirmed grant: state %q, %d launches, %v", launch.State, h.launches, err)
			}
		})
	}
}
