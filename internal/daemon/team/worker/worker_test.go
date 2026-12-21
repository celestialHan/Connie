package worker

import (
	"testing"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/team/internal/shared"
	"connie/internal/serverapi"
)

func TestCooperativeAgentAcceptsOnlyMemberNotices(t *testing.T) {
	owner := New(shared.RoleConfig{Client: &auth.Client{ID: "device"}}, nil, nil, "")
	notice := model.Event{Kind: shared.CooperativeNotice, Daemon: "device", Space: "space", InboxWorker: "member", InboxEpoch: 2}
	result, err := owner.HandleInboxEvent(t.Context(), notice)
	if err != nil || result.Kind != shared.Reminder || result.Target != nil {
		t.Fatalf("expected a reminder without direct session control, got %v, %v", result.Kind, err)
	}
	for _, change := range []func(event *model.Event){
		func(e *model.Event) { e.Kind = "task" },
		func(e *model.Event) { e.Daemon = "other" },
		func(e *model.Event) { e.Space = "" },
		func(e *model.Event) { e.InboxWorker = "" },
		func(e *model.Event) { e.InboxEpoch = 0 },
	} {
		invalid := notice
		change(&invalid)
		if result, err := owner.handleNotice(t.Context(), invalid); err != runtime.ErrBinding || result.Kind != shared.NoDelivery {
			t.Fatalf("invalid notice accepted: %+v", invalid)
		}
	}
}

func TestTurnCannotUseLocalMembership(t *testing.T) {
	w := &Worker{}
	caller := shared.TurnCaller(model.Spec{Task: "task"}, "turn-token", nil)
	if _, err := w.ClaimTask(t.Context(), caller, "task", "request"); err != runtime.ErrBinding {
		t.Fatalf("managed claim: %v", err)
	}
	if _, err := w.AddArtifact(t.Context(), caller, "file", "request"); err != runtime.ErrBinding {
		t.Fatalf("managed artifact: %v", err)
	}
	missing := shared.TurnCaller(model.Spec{Space: "space", Worker: "worker"}, "", nil)
	if _, err := w.ReadInbox(t.Context(), missing, model.InboxQuery{}); err != runtime.ErrBinding {
		t.Fatalf("missing credential: %v", err)
	}
}

func TestTurnReportsOnlyItsOwnResult(t *testing.T) {
	w := &Worker{}
	calls := 0
	caller := shared.TurnCaller(model.Spec{Task: "task"}, "turn-token", func(summary string) error {
		calls++
		if summary != "done" {
			t.Fatalf("unexpected summary %q", summary)
		}
		return nil
	})
	for _, report := range []model.TaskReport{
		{Kind: "progress"}, {Kind: "result", Task: "other"}, {Kind: "result", Outcome: "succeeded"}, {Kind: "result", Seq: "1"},
	} {
		if _, err := w.ReportTask(t.Context(), caller, report); err != serverapi.ErrInvalidInput {
			t.Fatalf("accepted report %+v: %v", report, err)
		}
	}
	out, err := w.ReportTask(t.Context(), caller, model.TaskReport{Kind: "result", Summary: "done"})
	if err != nil || out == nil || out.State != "queued" || out.Task != "task" || calls != 1 {
		t.Fatalf("result: %+v calls=%d err=%v", out, calls, err)
	}
}
