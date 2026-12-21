package dispatcher

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/team"
	"connie/internal/ipc"
	"connie/internal/serverapi"
)

type routerShellHost struct {
	team.Host
	proof model.Evidence
	key   string
}

func (h *routerShellHost) RouterShellBinding(key string) (model.Evidence, bool) {
	return h.proof, h.key == key
}

func TestRouterCLIUsesFreshProjectCredentials(t *testing.T) {
	const key = "local-session-key"
	h := &routerShellHost{key: key, proof: model.Evidence{
		Spec: model.Spec{Space: "project", Claim: "claim", Session: "session"}, Turn: "turn",
	}}
	read := ipc.RouterRequest{Method: http.MethodGet, Path: serverapi.Route("spaces", "project", "inbox", "message")}
	ack := ipc.RouterRequest{Method: http.MethodPost, Path: read.Path + "/ack",
		Body: json.RawMessage(`{"request_id":"inbox:message"}`)}
	denied := read.Path + "/denied"
	issueCount, forwarded, resyncs := 0, 0, 0
	d := &Dispatcher{Host: h, Client: &auth.Client{Token: "daemon-secret"}}
	d.Resync = func() { resyncs++ }
	d.Client.HTTP = serverapi.NewWithClient("https://server.invalid", &http.Client{Transport: daemontest.TransportFunc(func(req *http.Request) (*http.Response, error) {
		code, body := http.StatusOK, `{"data":{"text":"message"}}`
		authHeader := req.Header.Get("Authorization")
		headers := make(http.Header)
		switch req.URL.Path {
		case serverapi.Route("tokens"):
			issueCount++
			var fields map[string]string
			if err := json.NewDecoder(req.Body).Decode(&fields); err != nil {
				t.Fatal(err)
			}
			if authHeader != "Bearer daemon-secret" || fields["role"] != "router" || fields["space_id"] != "project" || fields["claim_id"] != "claim" {
				t.Fatal("role issuance did not use the verified Router binding")
			}
			body = fmt.Sprintf(`{"token":"router-%d","expires_at":%d}`, issueCount, time.Now().Add(30*time.Minute).UnixMilli())
		case read.Path:
			forwarded++
			if req.Method != http.MethodGet || authHeader != "Bearer router-2" || (req.Body != nil && req.Body != http.NoBody) {
				t.Fatal("read did not use the renewed short-lived credential")
			}
		case denied:
			code, body = http.StatusForbidden, `{"code":"unauthorized"}`
		case ack.Path:
			forwarded++
			var data map[string]string
			if req.Method != http.MethodPost || json.NewDecoder(req.Body).Decode(&data) != nil || data["request_id"] != "inbox:message" {
				t.Fatal("the ACK request identity changed during forwarding")
			}
			switch authHeader {
			case "Bearer router-1":
				code, body = http.StatusForbidden, `{"code":"unauthorized"}`
				headers.Set("X-Connie-Credential-Stale", "true")
			case "Bearer router-2":
				body = `{"state":"read"}`
			default:
				t.Fatal("ACK forwarded with incorrect credential")
			}
		default:
			t.Fatal("unexpected upstream route", req.URL.Path)
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: headers}, nil
	})})

	for _, route := range []string{
		"/v1/collab/spaces/other/inbox",
		"/v1/collab/spaces/project/../other/inbox",
		"/v1/collab/spaces/project/%2e%2e/other/inbox",
		"https://another.invalid/v1/collab/spaces/project",
		"/v1/collab/tokens",
	} {
		if _, code := d.DispatchRouterCLI(t.Context(), key, ipc.RouterRequest{Method: http.MethodGet, Path: route}); code != http.StatusForbidden {
			t.Fatalf("out-of-scope route %q returned %d", route, code)
		}
	}
	if _, code := d.DispatchRouterCLI(t.Context(), "other-key", read); code != http.StatusForbidden || issueCount != 0 || forwarded != 0 {
		t.Fatal("unauthorized requests reached Server")
	}

	value, code := d.DispatchRouterCLI(t.Context(), key, ack)
	if code != http.StatusOK || string(value.(json.RawMessage)) != `{"state":"read"}` || issueCount != 2 || forwarded != 2 {
		t.Fatalf("ACK did not renew and retry once (%d issues, %d attempts): %v, %d", issueCount, forwarded, value, code)
	}
	if _, code := d.DispatchRouterCLI(t.Context(), key, read); code != http.StatusOK || issueCount != 2 || forwarded != 3 {
		t.Fatal("the same local session could not use the refreshed grant")
	}
	if _, code := d.DispatchRouterCLI(t.Context(), key, ipc.RouterRequest{Method: http.MethodGet, Path: denied}); code != http.StatusForbidden || issueCount != 2 {
		t.Fatal("permission denial should not renew the credential")
	}
	if resyncs != 1 {
		t.Fatalf("only the successful ACK should trigger a resync, got %d", resyncs)
	}
	h.key = "replacement"
	if _, code := d.DispatchRouterCLI(t.Context(), key, read); code != http.StatusForbidden || forwarded != 3 {
		t.Fatal("replaced session could still reach Server")
	}
}

func TestRouterFinishForwardsResponseWithoutLocalSideEffects(t *testing.T) {
	spec := model.Spec{Space: "space", Claim: "claim", Session: "session"}
	h := &routerShellHost{key: "key", proof: model.Evidence{Spec: spec, Turn: "turn"}}
	path := serverapi.Route("spaces", spec.Space, "finish")
	response := object{"space_id": spec.Space, "state": "finished"}
	client := &auth.Client{Token: "daemon", HTTP: daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == serverapi.Route("tokens") {
			json.NewEncoder(w).Encode(object{"token": "cli", "expires_at": time.Now().Add(time.Hour).UnixMilli()})
			return
		}
		if r.URL.Path != path || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer cli" {
			t.Fatalf("unexpected finish request: %s %s", r.Method, r.URL.Path)
		}
		json.NewEncoder(w).Encode(response)
	}))}
	d := Dispatcher{Client: client, Host: h, Resync: func() { t.Fatal("finish must not trigger a scan") }}
	value, status := d.DispatchRouterCLI(t.Context(), h.key, ipc.RouterRequest{
		Method: http.MethodPost, Path: path, Body: json.RawMessage(`{"summary":"done","request_id":"id"}`),
	})
	raw, ok := value.(json.RawMessage)
	var got object
	if status != http.StatusOK || !ok || json.Unmarshal(raw, &got) != nil || got["space_id"] != spec.Space || got["state"] != "finished" {
		t.Fatalf("unexpected finish response: %d %v", status, value)
	}
}

func TestRouterCLIDerivesScopeAndSourceFromTurn(t *testing.T) {
	proof := model.Evidence{Spec: model.Spec{Space: "space", InboxItem: "original", Scope: json.RawMessage(`{"directories":["/approved"]}`)}}
	base := serverapi.Route("spaces", "space")
	req := ipc.RouterRequest{Method: http.MethodPost, Body: json.RawMessage(`{"request_id":"id","scope":{},"source_item_id":"other"}`)}
	for _, tc := range []struct{ route, field, want string }{
		{"/tasks", "scope", string(proof.Scope)},
		{"/spawns", "source_item_id", `"original"`},
	} {
		value, err := routerBody(proof, base+tc.route, req)
		if err != nil {
			t.Fatal(err)
		}
		fields := value.(map[string]json.RawMessage)
		if string(fields[tc.field]) != tc.want || string(fields["request_id"]) != `"id"` {
			t.Fatalf("unexpected %s request: %s", tc.route, fields)
		}
	}
	proof.Scope = nil
	if _, err := routerBody(proof, base+"/tasks", req); err == nil {
		t.Fatal("accepted a dispatch without a verified scope")
	}
}
