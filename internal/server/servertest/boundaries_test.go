package servertest

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"

	"connie/internal/protocol"
)

func TestHTTPRouteStatusCodes(t *testing.T) {
	l := newCollabL1(t)
	for _, tc := range []struct {
		method, path, bearer string
		status               int
	}{
		{"GET", "/v1/collab/workbench/spaces", "user-a", 200},
		{"GET", "/v1/collab/missing", "user-a", 404},
		{"CUSTOM", "/v1/collab/spaces", "user-a", 405},
		{"GET", "/v1/poll?executor_id=pc-1&agent_id=codex-1", "executor", 404},
		{"POST", "/fixture/feishu", "fixture", 404},
		{"GET", "/fixture/tasks/task-2", "fixture", 404},
		{"POST", "/v1/events", "executor", 404},
		{"PUT", "/v1/artifacts/task-2/output", "executor", 404},
		{"GET", "/v1/missing", "", 404},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			w := httptest.NewRecorder()
			l.app.ServeHTTP(w, req)
			l.expect(w, tc.status)
		})
	}
}

func TestCollabRoutingRequiresCredentialsBeforePathErrors(t *testing.T) {
	l := newCollabL1(t)
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/missing", 404},
		{"PUT", "/spaces", 405},
		{"GET", "/spaces//tasks", 400},
		{"GET", "/spaces/", 400},
		{"GET", "/workbench/%73paces", 200},
		{"GET", "/spaces/.", 400},
		{"GET", "/spaces", 404},
		{"POST", "/spaces/example/router/rename", 404},
		{"POST", "/spaces/example/workers/worker/rename", 404},
		{"POST", "/spaces/example/spawn-auto-approval/disable", 404},
		{"POST", "/spaces/example/workers/worker/delete", 404},
		{"POST", "/workbench/claims", 404},
		{"GET", "/workbench/spaces/example/artifacts", 404},
		{"GET", "/workbench/daemons/a/connect", 404},
		{"GET", "/workbench/spaces/example/workers/w/inbox", 404},
		{"GET", "/workbench%2Fspaces/example", 404},
		{"GET", "/wake", 404},
		{"POST", "/spaces/example/wake", 404},
		{"POST", "/spaces/example/questions", 404},
		{"GET", "/spaces/" + strings.Repeat("x", 1025), 400},
		{"HEAD", "/spaces", 405},
		{"get", "/spaces", 405},
		{"PUT", "/workbench/spaces/example/im", 405},
		{"GET", "/spaces%2Fexample", 404},
		{"GET", "", 404},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			for _, token := range []string{"", "unauthorized"} {
				l.expect(l.request(tc.method, collabURL+tc.path, token, "", nil), 403)
			}
			l.expect(l.request(tc.method, collabURL+tc.path, "user-a", "", nil), tc.status)
		})
	}
}

func TestJSONLineSeparatorsKeepWireSize(t *testing.T) {
	want := "line\u2028paragraph\u2029 " + `\u2028`
	raw := protocol.JSONBytes(want)
	if !bytes.Contains(raw, []byte("line\u2028paragraph\u2029")) {
		t.Fatalf("unexpected escaping: %q", raw)
	}
	got, err := protocol.DecodeJSON(raw)
	if err != nil || got != want {
		t.Fatalf("round trip %q: %v", got, err)
	}
}
