package daemon

import (
	"strings"
	"testing"
)

func TestInboxReminderMatrix(t *testing.T) {
	type expectations struct {
		router      routerRoute
		cooperative bool
	}
	cases := map[inboxKind]expectations{
		"message":               {routerTarget, true},
		"reply":                 {routerTarget, true},
		"task":                  {noRouterInbox, true},
		"cancel":                {noRouterInbox, true},
		"steer":                 {},
		"question":              {routerOnly, false},
		"worker_ready":          {routerOnly, false},
		"worker_joined":         {},
		"worker_message_notice": {routerTarget, false},
		"result_available":      {routerOnly, false},
	}
	for kind := range inboxPolicies {
		if _, ok := cases[kind]; !ok {
			t.Errorf("missing matrix row for %q", kind)
		}
	}
	for kind := range cases {
		if _, ok := inboxPolicies[kind]; !ok {
			t.Errorf("missing policy for %q", kind)
		}
	}
	cases["unknown"] = expectations{}
	for kind, want := range cases {
		t.Run(string(kind), func(t *testing.T) {
			w := work{Kind: string(kind), ID: "item-id", Space: "space-id", TargetRole: "router"}
			policy := reminderPolicy(w.Kind)
			if policy.known != (kind != "unknown") || policy.router != want.router {
				t.Errorf("known=%t router=%v, want known=%t router=%v", policy.known, policy.router, kind != "unknown", want.router)
			}
			item := cooperativeInboxItem{Kind: w.Kind}
			item.Data.Work = w.ID
			item.Data.Task.ID, item.Data.Task.State = "task-id", "accepted"
			if got := item.needsReminder(); got != want.cooperative {
				t.Errorf("cooperative reminder = %t, want %t", got, want.cooperative)
			}
			for _, prompt := range []string{routerInboxReminder(w), managedInboxReminder(w, "body"), item.delivery()} {
				if strings.Contains(prompt, blanketAuthorization) {
					t.Errorf("unexpected blanket authorization: %q", prompt)
				}
			}
		})
	}
}

func TestCooperativeReminderSkipsIneligibleTasks(t *testing.T) {
	for _, tc := range []struct {
		name, id, state string
		cancel, read    bool
	}{
		{name: "unaccepted", id: "task-id", state: "pending"},
		{name: "cancel requested", id: "task-id", state: "accepted", cancel: true},
		{name: "missing id", state: "accepted"},
		{name: "already read", id: "task-id", state: "accepted", read: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := cooperativeInboxItem{Kind: "task"}
			item.Data.Task.ID, item.Data.Task.State = tc.id, tc.state
			item.Data.Task.Cancel, item.Data.Read = tc.cancel, tc.read
			if item.needsReminder() {
				t.Fatal("expected task to be skipped")
			}
		})
	}
}
