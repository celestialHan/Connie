package collab

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"connie/internal/ipc"
	"connie/internal/serverapi"
)

func TestConsumeInboxOnlyConfirmsCompleteOutput(t *testing.T) {
	t.Setenv(ipc.RouterSocketEnv, "")
	t.Setenv(ipc.RouterKeyEnv, "")
	t.Setenv("CONNIE_ROUTER_TOKEN", "role-secret")
	t.Setenv("CONNIE_SESSION", "")
	t.Setenv("CONNIE_SPACE_ID", "space")
	t.Setenv("CONNIE_SESSION_ID", "")
	written := false
	acks := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			if r.URL.Query().Get("view") != "unread" {
				t.Error("missing unread filter")
			}
			io.WriteString(w, `{"items":[{"data":{"work_id":"one","text":"a"}},{"data":{"work_id":"two","detail_required":true}},{"data":{"work_id":"old","read":true}},{"data":{"work_id":"three","text":"c"}}],"has_more":true}`)
			return
		}
		var body struct {
			More []string `json:"additional_items"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.More) != 1 || body.More[0] != "three" {
			t.Error("incorrect acknowledgement batch")
		}
		acks <- r.URL.Path
		io.WriteString(w, `{"state":"read"}`)
	}))
	defer server.Close()
	t.Setenv("CONNIE_SERVER", server.URL)
	cmd := Request{Home: t.TempDir(), Name: "inbox", Role: "router", Options: map[string]string{}}
	err := ConsumeInbox(t.Context(), cmd, serverapi.New, func(out map[string]any) error { return io.ErrClosedPipe })
	if !errors.Is(err, io.ErrClosedPipe) || len(acks) != 0 {
		t.Fatalf("failed output: %v, acks=%d", err, len(acks))
	}
	err = ConsumeInbox(t.Context(), cmd, serverapi.New, func(out map[string]any) error {
		if len(acks) != 0 {
			t.Fatal("ack before output")
		}
		written = true
		return nil
	})
	if err != nil || !written || len(acks) != 1 || <-acks != serverapi.Route("spaces", "space", "inbox", "one", "ack") {
		t.Fatalf("unexpected confirmation: %v", err)
	}
}
