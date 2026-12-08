package handler

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"connie/internal/server/model"
)

var collabRoutes = registerCollabRoutes()
var collabMatcher, collabRoutesByMethod = newCollabMatcher(collabRoutes)

func registerCollabRoutes() []model.Route {
	// Preserve route order for the command list issued with role tokens.
	// Append new routes at the end.
	var routes []model.Route
	return append(routes,
		model.Route{Method: "POST", Path: "spaces", Roles: "worker user", Status: 201},
		model.Route{Method: "GET", Path: "spaces", Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: "spaces/:space", Roles: "worker router user", Status: 200},
		model.Route{Method: "POST", Path: model.DeleteSpaceRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: "spaces/:space/cooperative-registrations", Roles: "daemon", Status: 200},
		model.Route{Method: "POST", Path: model.CooperativeMembershipRoute, Roles: "daemon", Status: 200},
		model.Route{Method: "POST", Path: "spaces/:space/tasks/:task/cooperative-prepare", Roles: "daemon", Status: 200},
		model.Route{Method: "GET", Path: model.RouterInboxRoute, Roles: "router", Status: 200},
		model.Route{Method: "GET", Path: model.RouterInboxItemRoute, Roles: "router", Status: 200},
		model.Route{Method: "POST", Path: model.RouterInboxAckRoute, Roles: "router", Status: 200},
		model.Route{Method: "GET", Path: model.WorkerInboxRoute, Roles: "worker", Status: 200},
		model.Route{Method: "GET", Path: model.WorkerInboxItemRoute, Roles: "worker", Status: 200},
		model.Route{Method: "POST", Path: model.WorkerInboxAckRoute, Roles: "worker", Status: 200},
		model.Route{Method: "POST", Path: model.WorkerMessageRoute, Roles: "router", Status: 202},
		model.Route{Method: "POST", Path: "spaces/:space/workers/:worker/claims", Roles: "worker", Status: 200},
		model.Route{Method: "POST", Path: "spaces/:space/attachments", Roles: "worker", Status: 201},
		model.Route{Method: "POST", Path: "spaces/:space/workers/:worker/detach", Roles: "worker", Status: 202},
		model.Route{Method: "POST", Path: "spaces/:space/wake", Roles: "worker", Status: 202},
		model.Route{Method: "GET", Path: "spaces/:space/workers", Roles: "router user", Status: 200},
		model.Route{Method: "GET", Path: "spaces/:space/log", Roles: "router user", Status: 200},
		model.Route{Method: "GET", Path: "spaces/:space/artifacts", Roles: "router user", Status: 200},
		model.Route{Method: "GET", Path: "spaces/:space/tasks", Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: "spaces/:space/tasks/:task", Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.MessageRoute, Roles: "user", Status: 202},
		model.Route{Method: "POST", Path: model.RouterReplyRoute, Roles: "router", Status: 202},
		model.Route{Method: "POST", Path: "spaces/:space/inbox/:item/replies", Roles: "user", Status: 202},
		model.Route{Method: "POST", Path: "spaces/:space/tasks", Roles: "router", Status: 202},
		model.Route{Method: "POST", Path: "spaces/:space/tasks/:task/steer", Roles: "router", Status: 202},
		model.Route{Method: "POST", Path: "spaces/:space/tasks/:task/cancel", Roles: "router", Status: 202},
		model.Route{Method: "POST", Path: "spaces/:space/tasks/:task/reports", Roles: "worker", Status: 200},
		model.Route{Method: "POST", Path: "spaces/:space/tasks/:task/artifacts", Roles: "worker", Status: 201},
		model.Route{Method: "PUT", Path: "spaces/:space/tasks/:task/artifacts/:artifact", Roles: "worker", Status: 204},
		model.Route{Method: "POST", Path: "spaces/:space/questions", Roles: "worker", Status: 202},
		model.Route{Method: "POST", Path: "spaces/:space/decisions", Roles: "router", Status: 202},
		model.Route{Method: "POST", Path: "spaces/:space/finish", Roles: "router", Status: 200},
		model.Route{Method: "POST", Path: "spaces/:space/spawns", Roles: "router", Status: 202},
		model.Route{Method: "GET", Path: "spaces/:space/spawns/:spawn", Roles: "worker router user", Status: 200},
		model.Route{Method: "GET", Path: "approvals", Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: "approvals/:spawn", Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: "daemons/:daemon/capabilities", Roles: "daemon", Status: 200},
		model.Route{Method: "GET", Path: model.DaemonConnectRoute, Roles: "daemon", Status: 101},
		model.Route{Method: "GET", Path: "daemons/:daemon/work", Roles: "daemon", Status: 200},
		model.Route{Method: "POST", Path: "daemons/:daemon/receipts", Roles: "daemon", Status: 200},
		model.Route{Method: "POST", Path: "claims", Roles: "daemon", Status: 200},
		model.Route{Method: "POST", Path: "claims/:claim/events", Roles: "daemon", Status: 200},
		model.Route{Method: "POST", Path: "spawns/:spawn/consume", Roles: "daemon", Status: 200},
		model.Route{Method: "POST", Path: "tokens", Roles: "daemon", Status: 200},
		model.Route{Method: "GET", Path: "wake", Roles: "worker router user daemon", Status: 409},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + "spaces", Roles: "user", Status: 201},
		model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces", Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space", Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.DeleteSpaceRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.LocalSessionsRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.LocalSessionAttachRoute, Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/workers", Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/log", Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/artifacts", Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/tasks", Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/tasks/:task", Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.MessageRoute, Roles: "user", Status: 202},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + "spaces/:space/inbox/:item/replies", Roles: "user", Status: 202},
		model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/spawns/:spawn", Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "approvals", Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + "approvals/:spawn", Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.RenameRouterRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.RenameRouterRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.RenameWorkerRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.RenameWorkerRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.DeleteWorkerRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.DeleteWorkerRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.DisableSpawnAutoApprovalRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.DisableSpawnAutoApprovalRoute, Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: model.WorkbenchRouterApprovalRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRouterApprovalRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.WorkerMessageRoute, Roles: "user", Status: 202},
		model.Route{Method: "GET", Path: model.SpaceIMRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.SpaceIMRoute, Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + model.SpaceIMRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.SpaceIMRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkerCommandApprovalRoute, Roles: "daemon", Status: 202},
		model.Route{Method: "POST", Path: model.RenameSpaceRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.RenameSpaceRoute, Roles: "user", Status: 200},
		model.Route{Method: "GET", Path: model.MessageImageRoute, Roles: "user daemon", Status: 200},
		model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + model.MessageImageRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.EnableSpawnAutoApprovalRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.EnableSpawnAutoApprovalRoute, Roles: "user", Status: 200},
		model.Route{Method: "POST", Path: model.RouterMessageRoute, Roles: "worker", Status: 202},
	)
}

func newCollabMatcher(routes []model.Route) (*chi.Mux, map[string]map[string]model.Route) {
	mux := chi.NewRouter()
	byMethod := make(map[string]map[string]model.Route)
	for _, route := range routes {
		parts := strings.Split(route.Path, "/")
		for i, part := range parts {
			if name, ok := strings.CutPrefix(part, ":"); ok {
				parts[i] = "{" + name + "}"
			} else {
				parts[i] = url.PathEscape(part)
			}
		}
		pattern := "/" + strings.Join(parts, "/")
		// Only Find and Match use this mux. serveCollab handles the response.
		mux.MethodFunc(route.Method, pattern, func(w http.ResponseWriter, r *http.Request) {})
		if byMethod[route.Method] == nil {
			byMethod[route.Method] = make(map[string]model.Route)
		}
		byMethod[route.Method][pattern] = route
	}
	return mux, byMethod
}

func matchCollab(method string, segments []string) (model.Route, map[string]string, error) {
	// Escape each validated segment so a decoded slash remains inside its segment.
	parts := make([]string, len(segments))
	for i, segment := range segments {
		parts[i] = url.PathEscape(segment)
	}
	path := "/" + strings.Join(parts, "/")
	ctx := chi.NewRouteContext()
	if routes := collabRoutesByMethod[method]; routes != nil {
		if pattern := collabMatcher.Find(ctx, method, path); pattern != "" {
			params := make(map[string]string, len(ctx.URLParams.Keys))
			for i, key := range ctx.URLParams.Keys {
				// Find returns substrings of the path escaped above.
				params[key], _ = url.PathUnescape(ctx.URLParams.Values[i])
			}
			return routes[pattern], params, nil
		}
	}
	for otherMethod := range collabRoutesByMethod {
		if otherMethod == method {
			continue
		}
		ctx.Reset()
		if collabMatcher.Match(ctx, otherMethod, path) {
			return model.Route{}, nil, model.WrongMethod
		}
	}
	return model.Route{}, nil, model.NotFound
}
