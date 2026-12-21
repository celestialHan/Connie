package worker

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/shared"
)

func TestReportRetriesPersistedPayloadAfterMissingAcknowledgement(t *testing.T) {
	d := Worker{resources: shared.Resources{Client: &auth.Client{ID: "daemon"}, Store: daemontest.Store(t)}}
	b := store.Binding{Session: "cs_one", Space: "space", Task: "task", Claim: "claim", State: "detaching", Seq: 3}
	req := model.TaskReport{Kind: "result", Summary: "original", RequestID: "stable"}
	acknowledged := false
	send := func(task bool, method, path string, payload any) (object, error) {
		body := payload.(object)
		if !task || method != http.MethodPost || body["request_id"] != "stable" || body["summary"] != "original" {
			t.Fatalf("unexpected report %v", body)
		}
		if !acknowledged {
			return nil, errors.New("connection lost")
		}
		return object{"last_seq": json.Number("4")}, nil
	}
	if _, err := d.report(&b, req, send); err == nil {
		t.Fatal("accepted missing ACK")
	}
	saved, err := d.resources.Store.ReadBinding("", d.resources.ID, b.Session)
	if err != nil || saved.Seq != 3 || len(saved.Pending) == 0 {
		t.Fatalf("lost pending report: %+v %v", saved, err)
	}
	req.RequestID, req.Summary = "another", "changed"
	acknowledged = true
	if ack, err := d.report(&saved, req, send); err != nil || ack.LastSeq != 4 {
		t.Fatalf("report acknowledgement: %+v, %v", ack, err)
	}
	got, err := d.resources.Store.ReadBinding("", d.resources.ID, b.Session)
	if err != nil || got.State != "detached" || got.Task != "" || got.Claim != "" || got.Seq != 4 || len(got.Pending) != 0 {
		t.Fatalf("incomplete settlement: %+v %v", got, err)
	}
}
