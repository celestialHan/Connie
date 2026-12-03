package task

import "connie/internal/server/model"

func Register(routes []model.Route) {
	routes[6] = model.Route{Method: "POST", Path: "spaces/:space/tasks/:task/cooperative-prepare", Roles: "daemon", Status: 200}
	routes[20] = model.Route{Method: "GET", Path: "spaces/:space/artifacts", Roles: "router user", Status: 200}
	routes[21] = model.Route{Method: "GET", Path: "spaces/:space/tasks", Roles: "user", Status: 200}
	routes[22] = model.Route{Method: "GET", Path: "spaces/:space/tasks/:task", Roles: "user", Status: 200}
	routes[26] = model.Route{Method: "POST", Path: "spaces/:space/tasks", Roles: "router", Status: 202}
	routes[27] = model.Route{Method: "POST", Path: "spaces/:space/tasks/:task/steer", Roles: "router", Status: 202}
	routes[28] = model.Route{Method: "POST", Path: "spaces/:space/tasks/:task/cancel", Roles: "router", Status: 202}
	routes[29] = model.Route{Method: "POST", Path: "spaces/:space/tasks/:task/reports", Roles: "worker", Status: 200}
	routes[30] = model.Route{Method: "POST", Path: "spaces/:space/tasks/:task/artifacts", Roles: "worker", Status: 201}
	routes[31] = model.Route{Method: "PUT", Path: "spaces/:space/tasks/:task/artifacts/:artifact", Roles: "worker", Status: 204}
	routes[56] = model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/artifacts", Roles: "user", Status: 200}
	routes[57] = model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/tasks", Roles: "user", Status: 200}
	routes[58] = model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/tasks/:task", Roles: "user", Status: 200}
}
