package team_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
)

func TestServiceSerializesRemindersAndCLIBySession(t *testing.T) {
	client := &auth.Client{ID: "daemon", HTTP: daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Write([]byte(`{"token":"member","server_epoch":"epoch","expires_at":4102444800000}`))
			return
		}
		w.Write([]byte(`{"unread_count":1,"first_unread":3,"latest_cursor":3}`))
	}))}
	db := daemontest.Store(t)
	svc, shutdown := team.New(team.Config{Client: client, Store: db, Home: t.TempDir()})
	ctx := t.Context()
	member := model.Worker{ID: "worker", Space: "space", Session: "cs_one", Epoch: 1, State: "attached"}
	if err := db.Transaction(func(tx *store.Tx) error {
		return tx.Save(store.Sessions, "cooperative:cs_one", map[string]any{"worker_id": member.ID, "space_id": member.Space, "session_id": member.Session, "membership_epoch": 1, "attach_mode": "cooperative", "state": "attached"})
	}); err != nil {
		t.Fatal(err)
	}
	checkSend := func(session string, want error) {
		t.Helper()
		ref := model.SessionRef{Origin: client.HTTP.Origin(), Space: member.Space, Session: session}
		if _, err := svc.SendMessage(ctx, team.LocalCaller(ref), "", "hello", ""); !errors.Is(err, want) {
			t.Fatalf("send to %s: got %v, want %v", session, err, want)
		}
	}

	checkSend(member.Session, team.ErrSessionBusy)
	if err := svc.HandleInboxEvents(ctx, team.Events{Snapshot: &team.ExecutionSnapshot{Epoch: "epoch"}}); err != nil {
		t.Fatal(err)
	}
	delivered := false
	var err error
	notice := model.Event{ID: "inbox_3", Kind: team.CooperativeNotice, Daemon: client.ID, Space: member.Space, InboxWorker: member.ID, InboxEpoch: member.Epoch}
	events := team.Events{Projects: map[string][]team.Entry{member.Space: {{Event: notice}}}, Inbox: team.Inbox{
		Remind: func(ctx context.Context, events []model.Event, access team.ReminderAccess) {
			err = access.Notify(member, func(summary team.Summary) error {
				delivered = true
				checkSend(member.Session, team.ErrSessionBusy)
				// An unrelated session can proceed to the binding check.
				checkSend("cs_other", team.ErrSessionUnbound)
				return nil
			})
		},
		Retry: func() { t.Error("unexpected retry") },
	}}
	if err := svc.HandleInboxEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
	if err != nil || !delivered {
		t.Fatalf("reminder callback invoked=%v, err=%v", delivered, err)
	}
	checkSend(member.Session, team.ErrSessionUnbound)
	shutdown()
	checkSend(member.Session, team.ErrSessionBusy)
}
