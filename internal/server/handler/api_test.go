package handler

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connie/internal/protocol/devicerpc"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"

	"github.com/go-chi/chi/v5"
)

func TestCollabRoutes(t *testing.T) {
	var route model.Route
	api := &API{
		Execute: func(ctx context.Context, input *model.CollabInput, action coordination.Action) (string, error) {
			route = input.Route
			workbench := strings.HasPrefix(route.Path, model.WorkbenchRoutePrefix)
			if action.LocalUser != workbench || action.Authenticated == nil {
				t.Fatalf("missing authentication context for %+v", route)
			}
			var device bool
			switch route.Method + " " + route.Path {
			case "POST workbench/spaces/:space/local-sessions",
				"POST workbench/spaces/:space/local-sessions/attach",
				"GET workbench/spaces/:space/router/command-approval",
				"POST workbench/spaces/:space/router/command-approval":
				device = true
			}
			if action.AuthorizeOnly != device || (action.Operation == nil) != device {
				t.Fatalf("wrong execution path for %+v", route)
			}
			return "authorize", model.Forbidden
		},
		Device: func(ctx context.Context, req devicerpc.Request) (model.Object, int) {
			t.Fatal("device invoked without authorization")
			return nil, http.StatusForbidden
		},
	}
	router := api.NewRouter(nil)
	seen := make(map[string]bool)
	err := chi.Walk(router, func(method, pattern string, handler http.Handler, middleware ...func(next http.Handler) http.Handler) error {
		key := method + " " + pattern
		if seen[key] {
			t.Fatalf("duplicate route %s", key)
		}
		seen[key] = true
		path := strings.Split(pattern, "/")
		for i, part := range path {
			if strings.HasPrefix(part, "{") {
				path[i] = "id-" + strings.Trim(part, "{}")
			}
		}
		if _, ok := handler.(http.HandlerFunc); !ok {
			t.Fatalf("%s has unexpected handler %T", key, handler)
		}
		route = model.Route{}
		req := httptest.NewRequest(method, strings.Join(path, "/"), nil)
		ctx := context.WithValue(req.Context(), chi.RouteCtxKey, chi.NewRouteContext())
		if strings.HasPrefix(pattern, collabPrefix+"/workbench/") {
			ctx = ListenerContext(ctx, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			req.Host = "localhost"
			req.Header.Set("Origin", "http://localhost")
		} else {
			req.Header.Set("Authorization", "Bearer test")
		}
		req = req.WithContext(ctx)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != http.StatusForbidden || req.Pattern != pattern {
			t.Fatalf("%s resolved to %q, status %d", key, req.Pattern, response.Code)
		}
		if pattern == collabPrefix+"/daemons/{daemon}/connect" {
			if route.Path != "" {
				t.Fatal("WebSocket entered the HTTP transaction")
			}
			return nil
		}
		if route.Path != commandID(pattern) || route.Method != method || route.Status == 0 {
			t.Fatalf("%s matched %+v", key, route)
		}
		userOnly := strings.HasPrefix(route.Path, model.WorkbenchRoutePrefix) || route.Path == "approvals" || route.Path == "approvals/:spawn"
		if route.Roles == "" || userOnly != (route.Roles == "user") || !userOnly && strings.Contains(route.Roles, "user") {
			t.Fatalf("unexpected roles for %s: %q", key, route.Roles)
		}
		return nil
	})
	if err != nil || len(seen) != 68 {
		t.Fatalf("unexpected Chi routes: %d paths, %v", len(seen), err)
	}
}

// Chi sees the role check's closure. Check the underlying handlers at their
// declaration sites, before shared and inbox routes are mounted twice.
func TestDistinctCollabHandlers(t *testing.T) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "routes.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]token.Position)
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fn, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || fn.Sel.Name != "requireRole" {
			return true
		}
		name := types.ExprString(call.Args[1])
		pos := files.Position(call.Pos())
		if first, exists := seen[name]; exists {
			t.Errorf("%s registered at both %s and %s", name, first, pos)
		}
		seen[name] = pos
		return false
	})
	if len(seen) != 56 {
		t.Fatalf("expected 56 collaboration handlers, got %d", len(seen))
	}
}

func TestCollabMatchEscapedSegments(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, collabPrefix+"/%77orkbench/%73paces/a%2Fb/tasks/%252F", nil)
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, chi.NewRouteContext()))
	response := httptest.NewRecorder()
	(&API{}).NewRouter(nil).ServeHTTP(response, r)
	params := pathParams(r)
	if response.Code != http.StatusForbidden || commandID(r.Pattern) != "workbench/spaces/:space/tasks/:task" || params["space"] != "a/b" || params["task"] != "%2F" {
		t.Fatalf("route = %q, params = %v, status = %d", r.Pattern, params, response.Code)
	}
}

func TestEscapedSegments(t *testing.T) {
	segments, err := escapedSegments("/v1/collab/%2E/a%2Fb%252Fc")
	if err != nil || segments[2] != "." || segments[3] != "a/b%2Fc" {
		t.Fatalf("path = %q, %v", segments, err)
	}
	for _, bad := range []string{"/v1/collab/a/%FF", "/v1/collab/a/..", "/v1/collab/a/%XX"} {
		if _, err := escapedSegments(bad); err != model.Invalid {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestLogFailureInvalidDisplayName(t *testing.T) {
	level, reason, status := logFailure(model.InvalidDisplayName)
	if level != slog.LevelWarn || reason != "invalid_display_name" || status != http.StatusBadRequest {
		t.Fatalf("logFailure(model.InvalidDisplayName) = (%s, %q, %d), want (WARN, invalid_display_name, 400)", level, reason, status)
	}
}
