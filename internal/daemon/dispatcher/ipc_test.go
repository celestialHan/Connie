package dispatcher

import (
	"encoding/json"
	"testing"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/ipc"
)

func TestIPCSessionRejectsCrossProjectRequestsAndCredentialExports(t *testing.T) {
	db := daemontest.Store(t)
	client := &auth.Client{ID: "daemon", HTTP: daemontest.HTTP(nil)}
	svc, shutdown := team.New(team.Config{Client: client, Store: db})
	if err := svc.HandleInboxEvents(t.Context(), team.Events{Snapshot: &team.ExecutionSnapshot{Epoch: "epoch"}}); err != nil {
		t.Fatal(err)
	}
	defer shutdown()
	d := Dispatcher{Client: client, Team: svc}
	b := store.Binding{Origin: client.HTTP.Origin(), Session: "cs_one", Mode: "cooperative", Worker: "member", Space: "project", State: "attached"}
	if err := db.SaveBinding(client.ID, b); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"intervene", "open_session", "member_credential", "task_credential", "controlled_member_credential", "attach_cooperative", "claim_cooperative"} {
		raw, err := json.Marshal(object{"op": op, "session_id": b.Session})
		if err != nil {
			t.Fatal(err)
		}
		if _, status := d.DispatchIPC(t.Context(), raw); status != 400 {
			t.Fatalf("accepted old operation %s", op)
		}
	}
	for _, r := range []ipc.SessionRequest{
		{Operation: "inbox", Session: b.Session, Origin: b.Origin, Space: "another"},
		{Operation: "context", Session: b.Session, Origin: "https://other.example"},
		{Operation: "send", Session: b.Session, Origin: b.Origin, Target: "someone", Text: "hi"},
		{Operation: "member_credential", Session: b.Session, Origin: b.Origin},
	} {
		raw, err := json.Marshal(object{"op": "session", "request": r})
		if err != nil {
			t.Fatal(err)
		}
		if _, status := d.DispatchIPC(t.Context(), raw); status < 400 || status >= 500 {
			t.Fatalf("unexpected status %d for %s", status, r.Operation)
		}
	}
}

func TestIPCSessionValidatesCommandBeforeBinding(t *testing.T) {
	client := &auth.Client{ID: "daemon", HTTP: daemontest.HTTP(nil)}
	svc, shutdown := team.New(team.Config{Client: client, Store: daemontest.Store(t)})
	if err := svc.HandleInboxEvents(t.Context(), team.Events{Snapshot: &team.ExecutionSnapshot{Epoch: "epoch"}}); err != nil {
		t.Fatal(err)
	}
	defer shutdown()
	d := Dispatcher{Client: client, Team: svc}
	for _, tc := range []struct {
		request ipc.SessionRequest
		status  int
		code    string
	}{
		{ipc.SessionRequest{Operation: "attach", Mode: "controlled"}, 400, "invalid_options"},
		{ipc.SessionRequest{Operation: "collab start", Mode: "controlled", ProjectName: "project"}, 400, "invalid_options"},
		{ipc.SessionRequest{Operation: "collab start"}, 400, "invalid_options"},
		{ipc.SessionRequest{Operation: "report", Evidence: "unverified"}, 400, "invalid_options"},
		{ipc.SessionRequest{Operation: "member_credential"}, 400, "invalid_options"},
		{ipc.SessionRequest{Operation: "send", Text: "hello"}, 404, "session_unbound"},
		{ipc.SessionRequest{Operation: "inbox"}, 400, "invalid_binding"},
	} {
		r := tc.request
		r.Session, r.Origin, r.Space = "cs_one", client.HTTP.Origin(), "project"
		raw, err := json.Marshal(object{"op": "session", "request": r})
		if err != nil {
			t.Fatal(err)
		}
		out, status := d.DispatchIPC(t.Context(), raw)
		if status != tc.status || out.(object)["code"] != tc.code {
			t.Errorf("%s: got %d %v, want %d %s", r.Operation, status, out, tc.status, tc.code)
		}
	}
}
