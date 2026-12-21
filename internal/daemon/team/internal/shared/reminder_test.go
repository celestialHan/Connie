package shared

import (
	"strings"
	"testing"

	"connie/internal/daemon/model"
)

func TestManagedInboxReminderScopesAssignmentAuthorization(t *testing.T) {
	for _, tc := range []struct {
		kind, sender, route string
	}{
		{"cancel", "", "Stop the referenced task"},
		{"steer", "", "running task only"},
		{"message", "user", "to the user"},
		{"message", "router", "with the Router"},
		{"reply", "", "with the Router"},
		{"task", "", "via connie report result"},
	} {
		t.Run(tc.kind+"-"+tc.sender, func(t *testing.T) {
			item := model.Event{ID: "item-id", Space: "space-id", Kind: tc.kind, SenderRole: tc.sender}
			const body = "Review a2 only. Do not edit code."
			prompt := WorkerReminder(&item, 3)
			if !strings.HasPrefix(prompt, "[Connie space="+item.Space+" kind="+tc.kind+" item=item-id") ||
				strings.Contains(prompt, body) || !strings.Contains(prompt, "3 unread. Read with connie inbox --item item-id") || !strings.Contains(prompt, tc.route) ||
				strings.Contains(prompt, "Claimed task") != (tc.kind == "task") ||
				strings.Contains(prompt, "action=ack") || strings.Contains(prompt, "already authorized by the user") {
				t.Fatalf("unexpected reminder: %q", prompt)
			}
		})
	}
}
