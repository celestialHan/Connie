package space

import "connie/internal/server/model"

func Register(routes []model.Route) {
	routes[75] = model.Route{Method: "GET", Path: model.SpaceIMRoute, Roles: "user", Status: 200}
	routes[76] = model.Route{Method: "POST", Path: model.SpaceIMRoute, Roles: "user", Status: 200}
	routes[77] = model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + model.SpaceIMRoute, Roles: "user", Status: 200}
	routes[78] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.SpaceIMRoute, Roles: "user", Status: 200}
	routes[0] = model.Route{Method: "POST", Path: "spaces", Roles: "worker user", Status: 201}
	routes[1] = model.Route{Method: "GET", Path: "spaces", Roles: "user", Status: 200}
	routes[2] = model.Route{Method: "GET", Path: "spaces/:space", Roles: "worker router user", Status: 200}
	routes[3] = model.Route{Method: "POST", Path: model.DeleteSpaceRoute, Roles: "user", Status: 200}
	routes[7] = model.Route{Method: "GET", Path: model.RouterInboxRoute, Roles: "router", Status: 200}
	routes[8] = model.Route{Method: "GET", Path: model.RouterInboxItemRoute, Roles: "router", Status: 200}
	routes[9] = model.Route{Method: "POST", Path: model.RouterInboxAckRoute, Roles: "router", Status: 200}
	routes[10] = model.Route{Method: "GET", Path: model.WorkerInboxRoute, Roles: "worker", Status: 200}
	routes[11] = model.Route{Method: "GET", Path: model.WorkerInboxItemRoute, Roles: "worker", Status: 200}
	routes[12] = model.Route{Method: "POST", Path: model.WorkerInboxAckRoute, Roles: "worker", Status: 200}
	routes[13] = model.Route{Method: "POST", Path: model.WorkerMessageRoute, Roles: "router", Status: 202}
	routes[17] = model.Route{Method: "POST", Path: "spaces/:space/wake", Roles: "worker", Status: 202}
	routes[19] = model.Route{Method: "GET", Path: "spaces/:space/log", Roles: "router user", Status: 200}
	routes[23] = model.Route{Method: "POST", Path: model.MessageRoute, Roles: "user", Status: 202}
	routes[24] = model.Route{Method: "POST", Path: model.RouterReplyRoute, Roles: "router", Status: 202}
	routes[25] = model.Route{Method: "POST", Path: "spaces/:space/inbox/:item/replies", Roles: "user", Status: 202}
	routes[32] = model.Route{Method: "POST", Path: "spaces/:space/questions", Roles: "worker", Status: 202}
	routes[33] = model.Route{Method: "POST", Path: "spaces/:space/decisions", Roles: "router", Status: 202}
	routes[34] = model.Route{Method: "POST", Path: "spaces/:space/finish", Roles: "router", Status: 200}
	routes[47] = model.Route{Method: "GET", Path: "wake", Roles: "worker router user daemon", Status: 409}
	routes[48] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + "spaces", Roles: "user", Status: 201}
	routes[49] = model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces", Roles: "user", Status: 200}
	routes[50] = model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space", Roles: "user", Status: 200}
	routes[51] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.DeleteSpaceRoute, Roles: "user", Status: 200}
	routes[55] = model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/log", Roles: "user", Status: 200}
	routes[59] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.MessageRoute, Roles: "user", Status: 202}
	routes[60] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + "spaces/:space/inbox/:item/replies", Roles: "user", Status: 202}
	routes[64] = model.Route{Method: "POST", Path: model.RenameRouterRoute, Roles: "user", Status: 200}
	routes[65] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.RenameRouterRoute, Roles: "user", Status: 200}
	routes[70] = model.Route{Method: "POST", Path: model.DisableSpawnAutoApprovalRoute, Roles: "user", Status: 200}
	routes[71] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.DisableSpawnAutoApprovalRoute, Roles: "user", Status: 200}
	routes[72] = model.Route{Method: "GET", Path: model.WorkbenchRouterApprovalRoute, Roles: "user", Status: 200}
	routes[73] = model.Route{Method: "POST", Path: model.WorkbenchRouterApprovalRoute, Roles: "user", Status: 200}
	routes[74] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.WorkerMessageRoute, Roles: "user", Status: 202}
	routes[79] = model.Route{Method: "POST", Path: model.WorkerCommandApprovalRoute, Roles: "daemon", Status: 202}
	routes[80] = model.Route{Method: "POST", Path: model.RenameSpaceRoute, Roles: "user", Status: 200}
	routes[81] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.RenameSpaceRoute, Roles: "user", Status: 200}
	routes[82] = model.Route{Method: "GET", Path: model.MessageImageRoute, Roles: "user daemon", Status: 200}
	routes[83] = model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + model.MessageImageRoute, Roles: "user", Status: 200}
	routes[84] = model.Route{Method: "POST", Path: model.EnableSpawnAutoApprovalRoute, Roles: "user", Status: 200}
	routes[85] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.EnableSpawnAutoApprovalRoute, Roles: "user", Status: 200}
}
