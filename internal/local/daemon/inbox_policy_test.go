package daemon

import (
	"strings"
	"testing"
)

func TestInboxReminderMatrix(t *testing.T) {
	type expectations struct {
		router, managed, cooperative bool
		delivered                    bool // cooperative inbox includes this item
	}
	cases := map[inboxKind]expectations{
		"message":               {router: true, managed: true, cooperative: true, delivered: true},
		"reply":                 {router: true, managed: true, cooperative: true, delivered: true},
		"task":                  {managed: true, cooperative: true, delivered: true},
		"cancel":                {delivered: true},
		"steer":                 {},
		"question":              {},
		"worker_ready":          {},
		"worker_joined":         {},
		"worker_message_notice": {},
		"result_available":      {},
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
			check := func(path, prompt string, authorized bool) {
				t.Helper()
				if got := strings.Contains(prompt, executeInboxAssignment); got != authorized {
					t.Errorf("%s authorization = %t, want %t", path, got, authorized)
				}
			}
			check("router", routerInboxReminder(w), want.router)
			check("managed", managedInboxReminder(w, "body"), want.managed)
			item := cooperativeInboxItem{Kind: w.Kind}
			item.Data.Work = w.ID
			item.Data.Task.ID, item.Data.Task.State = "task-id", "accepted"
			var prompt strings.Builder
			if !item.appendReminder(&prompt, 4096, true) || (prompt.Len() > 0) != want.delivered {
				t.Errorf("unexpected cooperative delivery: %q", prompt.String())
			}
			check("cooperative", prompt.String(), want.cooperative)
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
			var prompt strings.Builder
			if !item.appendReminder(&prompt, 4096, true) || prompt.Len() != 0 {
				t.Fatalf("expected task to be skipped, got %q", prompt.String())
			}
		})
	}
}
