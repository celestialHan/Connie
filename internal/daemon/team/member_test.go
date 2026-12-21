package team_test

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/serverapi"
)

func TestListLocalSessionsReportsBindingAvailability(t *testing.T) {
	home, candidate := daemontest.DiscoverableClaudeSession(t)
	db := daemontest.Store(t)
	client := &auth.Client{ID: "daemon-a"}
	d, shutdown := team.New(team.Config{Client: client, Store: db, Home: home, Ready: func() bool { return true }})
	if err := d.HandleInboxEvents(t.Context(), team.Events{Snapshot: &team.ExecutionSnapshot{Epoch: "epoch"}}); err != nil {
		t.Fatal(err)
	}
	defer shutdown()
	checkSessionAvailability(t, d, "current", candidate.ID, "available")
	if _, err := d.AttachLocalSession(t.Context(), "current", "cs_missing"); !errors.Is(err, team.ErrSessionNotFound) {
		t.Fatalf("attach missing session: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "sessions")); !os.IsNotExist(err) {
		t.Fatalf("listing an unbound session should leave the binding directory absent: %v", err)
	}
	for _, test := range []struct{ state, space, want string }{
		{"attached", "current", "attached_to_current"},
		{"pending_attach", "current", "available"},
		{"detaching", "current", "attached_to_current"},
		{"attached", "other", "bound_to_other"},
		{"pending_attach", "other", "bound_to_other"},
		{"detached", "other", "available"},
	} {
		t.Run(test.state+"/"+test.space, func(t *testing.T) {
			binding := store.Binding{Session: candidate.ID, Space: test.space, State: test.state,
				Mode: "cooperative", AgentType: candidate.AgentType, CWD: home}
			if err := db.SaveBinding(client.ID, binding); err != nil {
				t.Fatal(err)
			}
			checkSessionAvailability(t, d, "current", candidate.ID, test.want)
			if _, err := os.Stat(filepath.Join(home, "sessions")); !os.IsNotExist(err) {
				t.Fatalf("session access created a legacy directory: %v", err)
			}
		})
	}
}

func TestListLocalSessionsAllowsRetryAfterFailedRegistration(t *testing.T) {
	home, candidate := daemontest.DiscoverableClaudeSession(t)
	requests := 0
	api := daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost || r.URL.Path != serverapi.Route("spaces", "current", "cooperative-registrations") {
			t.Errorf("unexpected server request: %s %s", r.Method, r.URL.Path)
		}
		http.Error(w, "registration unavailable", http.StatusServiceUnavailable)
	}))
	db := daemontest.Store(t)
	client := &auth.Client{ID: "daemon-a", HTTP: api}
	d, shutdown := team.New(team.Config{Client: client, Store: db, Home: home, Ready: func() bool { return true }})
	if err := d.HandleInboxEvents(t.Context(), team.Events{Snapshot: &team.ExecutionSnapshot{Epoch: "epoch"}}); err != nil {
		t.Fatal(err)
	}
	defer shutdown()
	if _, err := d.AttachLocalSession(t.Context(), "current", candidate.ID); err == nil {
		t.Fatal("expected registration to fail")
	}
	binding, err := db.ReadBinding(home, client.ID, candidate.ID)
	if err != nil || binding.State != "pending_attach" || binding.Space != "current" {
		t.Fatalf("binding after failed registration: %+v, %v", binding, err)
	}
	checkSessionAvailability(t, d, "current", candidate.ID, "available")
	checkSessionAvailability(t, d, "other", candidate.ID, "bound_to_other")
	if requests != 1 {
		t.Fatalf("expected one registration request and no list status requests, got %d", requests)
	}
}

func checkSessionAvailability(t *testing.T, service team.Service, space, id, want string) {
	t.Helper()
	items, err := service.ListLocalSessions(t.Context(), space)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != id || items[0].Availability != want {
		t.Fatalf("list local sessions: %+v, want %s with availability %s", items, id, want)
	}
}
