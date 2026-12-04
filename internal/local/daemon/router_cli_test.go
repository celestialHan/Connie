package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/ipc"
)

type routerShellHost struct {
	host.Host
	proof host.Evidence
	key   string
}

func (h *routerShellHost) RouterShellBinding(key string) (host.Evidence, bool) {
	return h.proof, h.key == key
}

func TestRouterCLIUsesFreshProjectCredentials(t *testing.T) {
	const key = "local-session-key"
	h := &routerShellHost{key: key, proof: host.Evidence{
		Spec: host.Spec{Space: "project", Claim: "claim", Session: "session"}, Turn: "turn",
	}}
	read := ipc.RouterRequest{Method: http.MethodGet, Path: collabclient.Route("spaces", "project", "inbox", "message")}
	ack := ipc.RouterRequest{Method: http.MethodPost, Path: read.Path + "/ack",
		Body: json.RawMessage(`{"request_id":"inbox:message"}`)}
	denied := read.Path + "/denied"
	issueCount, forwarded := 0, 0
	d := &Daemon{Host: h, Token: "daemon-secret"}
	d.HTTP = collabclient.NewWithClient("https://server.invalid", &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
		code, body := http.StatusOK, `{"data":{"text":"message"}}`
		auth := req.Header.Get("Authorization")
		headers := make(http.Header)
		switch req.URL.Path {
		case collabclient.Route("tokens"):
			issueCount++
			var fields map[string]string
			if err := json.NewDecoder(req.Body).Decode(&fields); err != nil {
				t.Fatal(err)
			}
			if auth != "Bearer daemon-secret" || fields["role"] != "router" || fields["space_id"] != "project" || fields["claim_id"] != "claim" {
				t.Fatal("role issuance did not use the verified Router binding")
			}
			body = fmt.Sprintf(`{"token":"router-%d","expires_at":%d}`, issueCount, time.Now().Add(30*time.Minute).UnixMilli())
		case read.Path:
			forwarded++
			if req.Method != http.MethodGet || auth != "Bearer router-2" || (req.Body != nil && req.Body != http.NoBody) {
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
			switch auth {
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
		if _, code := d.routerCLI(t.Context(), key, ipc.RouterRequest{Method: http.MethodGet, Path: route}); code != http.StatusForbidden {
			t.Fatalf("out-of-scope route %q returned %d", route, code)
		}
	}
	if _, code := d.routerCLI(t.Context(), "other-key", read); code != http.StatusForbidden || issueCount != 0 || forwarded != 0 {
		t.Fatal("unauthorized requests reached Server")
	}

	// Simulate a long-running process with an expired cached server grant.
	fields, _ := json.Marshal(object{"role": "router", "space_id": "project", "claim_id": "claim"})
	d.credentials = map[string]credential{string(fields): {Token: "expired", Expires: time.Now().Add(-time.Hour).UnixMilli()}}
	value, code := d.routerCLI(t.Context(), key, ack)
	if code != http.StatusOK || string(value.(json.RawMessage)) != `{"state":"read"}` || issueCount != 2 || forwarded != 2 {
		t.Fatalf("ACK did not renew and retry once (%d issues, %d attempts): %v, %d", issueCount, forwarded, value, code)
	}
	if _, code := d.routerCLI(t.Context(), key, read); code != http.StatusOK || issueCount != 2 || forwarded != 3 {
		t.Fatal("the same local session could not use the refreshed grant")
	}
	if _, code := d.routerCLI(t.Context(), key, ipc.RouterRequest{Method: http.MethodGet, Path: denied}); code != http.StatusForbidden || issueCount != 2 {
		t.Fatal("permission denial should not renew the credential")
	}
	h.key = "replacement"
	if _, code := d.routerCLI(t.Context(), key, read); code != http.StatusForbidden || forwarded != 3 {
		t.Fatal("replaced session could still reach Server")
	}
}
