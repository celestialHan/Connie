package worker

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/team/internal/shared"
)

func TestControlledInboxReturnsCompleteCLIItem(t *testing.T) {
	text := strings.Repeat("详", 33001)
	api := daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer task" {
			t.Fatal("lost task credential")
		}
		json.NewEncoder(w).Encode(object{"kind": "message", "data": object{"work_id": "note", "text": text, "sender_role": "user"}})
	}))
	worker := Worker{resources: shared.Resources{Client: &auth.Client{HTTP: api}}}
	got, err := worker.readTurnInbox(t.Context(), model.Spec{Space: "project", Worker: "worker"}, "task", model.InboxQuery{Item: "note"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Data == nil || got.Data.ID != "note" || got.Data.Text != text || got.Data.SenderRole != "user" {
		t.Fatal("truncated CLI item")
	}
}
