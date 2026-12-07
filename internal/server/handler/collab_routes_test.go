package handler

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connie/internal/server/httpx"
	"connie/internal/server/model"
)

func TestCollabRouteOrder(t *testing.T) {
	// The order and metadata are part of the role token command list contract.
	const baseline = `POST spaces worker user 201
GET spaces user 200
GET spaces/:space worker router user 200
POST spaces/:space/delete user 200
POST spaces/:space/cooperative-registrations daemon 200
POST spaces/:space/cooperative-membership daemon 200
POST spaces/:space/tasks/:task/cooperative-prepare daemon 200
GET spaces/:space/inbox router 200
GET spaces/:space/inbox/:item router 200
POST spaces/:space/inbox/:item/ack router 200
GET spaces/:space/workers/:worker/inbox worker 200
GET spaces/:space/workers/:worker/inbox/:item worker 200
POST spaces/:space/workers/:worker/inbox/:item/ack worker 200
POST spaces/:space/workers/:worker/messages router 202
POST spaces/:space/workers/:worker/claims worker 200
POST spaces/:space/attachments worker 201
POST spaces/:space/workers/:worker/detach worker 202
POST spaces/:space/wake worker 202
GET spaces/:space/workers router user 200
GET spaces/:space/log router user 200
GET spaces/:space/artifacts router user 200
GET spaces/:space/tasks user 200
GET spaces/:space/tasks/:task user 200
POST spaces/:space/messages user 202
POST spaces/:space/messages/:item/replies router 202
POST spaces/:space/inbox/:item/replies user 202
POST spaces/:space/tasks router 202
POST spaces/:space/tasks/:task/steer router 202
POST spaces/:space/tasks/:task/cancel router 202
POST spaces/:space/tasks/:task/reports worker 200
POST spaces/:space/tasks/:task/artifacts worker 201
PUT spaces/:space/tasks/:task/artifacts/:artifact worker 204
POST spaces/:space/questions worker 202
POST spaces/:space/decisions router 202
POST spaces/:space/finish router 200
POST spaces/:space/spawns router 202
GET spaces/:space/spawns/:spawn worker router user 200
GET approvals user 200
POST approvals/:spawn user 200
POST daemons/:daemon/capabilities daemon 200
GET daemons/:daemon/connect daemon 101
GET daemons/:daemon/work daemon 200
POST daemons/:daemon/receipts daemon 200
POST claims daemon 200
POST claims/:claim/events daemon 200
POST spawns/:spawn/consume daemon 200
POST tokens daemon 200
GET wake worker router user daemon 409
POST workbench/spaces user 201
GET workbench/spaces user 200
GET workbench/spaces/:space user 200
POST workbench/spaces/:space/delete user 200
POST workbench/spaces/:space/local-sessions user 200
POST workbench/spaces/:space/local-sessions/attach user 200
GET workbench/spaces/:space/workers user 200
GET workbench/spaces/:space/log user 200
GET workbench/spaces/:space/artifacts user 200
GET workbench/spaces/:space/tasks user 200
GET workbench/spaces/:space/tasks/:task user 200
POST workbench/spaces/:space/messages user 202
POST workbench/spaces/:space/inbox/:item/replies user 202
GET workbench/spaces/:space/spawns/:spawn user 200
GET workbench/approvals user 200
POST workbench/approvals/:spawn user 200
POST spaces/:space/router/rename user 200
POST workbench/spaces/:space/router/rename user 200
POST spaces/:space/workers/:worker/rename user 200
POST workbench/spaces/:space/workers/:worker/rename user 200
POST spaces/:space/workers/:worker/delete user 200
POST workbench/spaces/:space/workers/:worker/delete user 200
POST spaces/:space/spawn-auto-approval/disable user 200
POST workbench/spaces/:space/spawn-auto-approval/disable user 200
GET workbench/spaces/:space/router/command-approval user 200
POST workbench/spaces/:space/router/command-approval user 200
POST workbench/spaces/:space/workers/:worker/messages user 202
GET spaces/:space/im user 200
POST spaces/:space/im user 200
GET workbench/spaces/:space/im user 200
POST workbench/spaces/:space/im user 200
POST spaces/:space/worker-command-approvals daemon 202
POST spaces/:space/rename user 200
POST workbench/spaces/:space/rename user 200
GET spaces/:space/messages/:message/images/:image user daemon 200
GET workbench/spaces/:space/messages/:message/images/:image user 200
POST spaces/:space/spawn-auto-approval/enable user 200
POST workbench/spaces/:space/spawn-auto-approval/enable user 200`
	want := strings.Split(baseline, "\n")
	if len(collabRoutes) != len(want) {
		t.Fatalf("registered %d routes, want %d", len(collabRoutes), len(want))
	}
	for i, route := range collabRoutes {
		if route.Path == "" {
			t.Fatalf("route %d has an empty path", i)
		}
		got := fmt.Sprintf("%s %s %s %d", route.Method, route.Path, route.Roles, route.Status)
		if got != want[i] {
			t.Errorf("route %d = %q, want %q", i, got, want[i])
		}
		t.Run(route.Method+" "+route.Path, func(t *testing.T) {
			segments := strings.Split(route.Path, "/")
			for i, segment := range segments {
				if name, ok := strings.CutPrefix(segment, ":"); ok {
					segments[i] = "id-" + name
				}
			}
			matched, _, err := matchCollab(route.Method, segments)
			if err != nil || matched != route {
				t.Fatalf("match returned %+v, %v, want %+v", matched, err, route)
			}
		})
	}
}

func TestCollabMatchRequest(t *testing.T) {
	for _, tt := range []struct {
		method string
		path   string
		want   error
	}{
		{http.MethodGet, "/spaces/.", model.Invalid},
		{http.MethodGet, "/spaces/..", model.Invalid},
		{http.MethodGet, "/spaces//tasks", model.Invalid},
		{http.MethodGet, "/spaces/", model.Invalid},
		{http.MethodGet, "/spaces/%FF", model.Invalid},
		{http.MethodGet, "/spaces/" + strings.Repeat("x", 1025), model.Invalid},
		{http.MethodHead, "/spaces", model.WrongMethod},
		{"get", "/spaces", model.WrongMethod},
		{"CUSTOM", "/spaces", model.WrongMethod},
		{http.MethodPut, "/spaces/example/im", model.WrongMethod},
		{http.MethodGet, "/spaces/example/no-such-route", model.NotFound},
		{http.MethodGet, "/spaces%2Fexample", model.NotFound},
		{http.MethodGet, "", model.NotFound},
	} {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			call := collabCall{CollabInput: &model.CollabInput{}}
			r := httptest.NewRequest(tt.method, "/v1/collab"+tt.path, nil)
			if err := call.matchRequest(r); err != tt.want {
				t.Fatalf("match error = %v, want %v", err, tt.want)
			}
		})
	}

	// net/http rejects malformed escapes before dispatching to matchRequest.
	if _, err := httpx.EscapedSegments("/v1/collab/spaces/%ZZ"); err != model.Invalid {
		t.Errorf("malformed escape error = %v, want %v", err, model.Invalid)
	}
}

func TestCollabMatchEscapedSegments(t *testing.T) {
	call := collabCall{CollabInput: &model.CollabInput{}}
	r := httptest.NewRequest(http.MethodGet, "/v1/collab/%73paces/a%2Fb/tasks/%252F", nil)
	if err := call.matchRequest(r); err != nil {
		t.Fatal(err)
	}
	if call.Route.Path != "spaces/:space/tasks/:task" || call.Params["space"] != "a/b" || call.Params["task"] != "%2F" {
		t.Fatalf("route = %q, params = %v", call.Route.Path, call.Params)
	}
}

func TestDaemonUpgradeRejectsRequestBody(t *testing.T) {
	l := newCollabL1(t)
	req := httptest.NewRequest(http.MethodGet, collabURL+"/daemons/daemon-a/connect", strings.NewReader(`{"token":"synthetic"}`))
	req.Header.Set("Authorization", "Bearer daemon-a")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString(make([]byte, 16)))
	_, listener := startDaemonTestServer(t, l.app, time.Second)
	transport := &http.Transport{DialContext: listener.dial}
	defer transport.CloseIdleConnections()
	req.URL.Scheme, req.URL.Host = "http", "connie.invalid"
	req.RequestURI = ""
	client := &http.Client{Transport: transport, Timeout: time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("upgrade with body: got HTTP %d", res.StatusCode)
	}
}
