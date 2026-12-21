package dispatcher

import (
	"encoding/json"
	"net/http"
	"testing"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/team"
	"connie/internal/ipc"
	"connie/internal/serverapi"
)

type workerShellHost struct {
	team.Host
	proof model.Evidence
}

func (h workerShellHost) WorkerShellBinding(key string) (model.Evidence, string, bool) {
	return h.proof, "turn-token", key == "worker-key"
}
func (h workerShellHost) QueueWorkerReport(key string, proof model.Evidence, summary string) error {
	return runtime.ErrBinding
}

func TestWorkerCLIScopesRequestsToCurrentTurn(t *testing.T) {
	status, wakes, calls := http.StatusConflict, 0, 0
	client := &auth.Client{HTTP: daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != serverapi.Route("spaces", "space", "workers", "member", "inbox", "note", "ack") ||
			r.Header.Get("Authorization") != "Bearer turn-token" {
			t.Fatal("unexpected inbox confirmation")
		}
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(object{})
	}))}
	host := workerShellHost{proof: model.Evidence{Spec: model.Spec{Space: "space", Worker: "member", Session: "session", Task: "task"}, Turn: "turn"}}
	svc, shutdown := team.New(team.Config{Client: client})
	defer shutdown()
	d := Dispatcher{Client: client, Host: host, Team: svc, Resync: func() { wakes++ }}
	ack := ipc.SessionRequest{Operation: "inbox", Ack: "note"}
	if _, code := d.DispatchWorkerCLI(t.Context(), "router-key", ack); code != 403 {
		t.Fatal("wrong role accepted")
	}
	for _, req := range []ipc.SessionRequest{
		{Operation: "inbox", Space: "other", Ack: "note"},
		{Operation: "inbox", Session: "other", Ack: "note"},
		{Operation: "report", Kind: "result", Task: "other", Summary: "done"},
		{Operation: "send", Target: "other"},
		{Operation: "shutdown"}, {Operation: "claim"}, {Operation: "attach"}, {Operation: "approvals"},
	} {
		if _, code := d.DispatchWorkerCLI(t.Context(), "worker-key", req); code < 400 {
			t.Fatalf("accepted %+v", req)
		}
	}
	if calls != 0 {
		t.Fatal("unauthorized request reached Server")
	}
	if _, code := d.DispatchWorkerCLI(t.Context(), "worker-key", ack); code != status || wakes != 0 {
		t.Fatalf("rejected ACK: status=%d wakes=%d", code, wakes)
	}
	status = http.StatusOK
	if _, code := d.DispatchWorkerCLI(t.Context(), "worker-key", ack); code != status || wakes != 1 {
		t.Fatalf("accepted ACK: status=%d wakes=%d", code, wakes)
	}
}
