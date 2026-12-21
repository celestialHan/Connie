package runtime

import (
	"context"
	"testing"
)

type recordingQueue struct {
	reminderQueue
	thread string
}

func (q *recordingQueue) Queue(ctx context.Context, thread, prompt string) error {
	q.thread = thread
	return nil
}

func TestServiceOnlySendsToResolvedTargets(t *testing.T) {
	rt := Local()
	q := &recordingQueue{}
	target := bindReminder(q, "original")
	target.Thread = "other"
	if err := rt.SendReminder(t.Context(), target, "notice"); err != nil || q.thread != "original" {
		t.Fatal("reminder changed destination", q.thread, err)
	}
	if err := rt.SendReminder(t.Context(), ReminderTarget{Thread: "other"}, "notice"); err != ErrUnavailable {
		t.Fatal("unresolved target accepted", err)
	}
}
