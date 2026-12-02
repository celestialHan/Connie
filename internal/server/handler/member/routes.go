package member

import "connie/internal/server/model"

func Register(routes []model.Route) {
	routes[4] = model.Route{Method: "POST", Path: "spaces/:space/cooperative-registrations", Roles: "daemon", Status: 200}
	routes[5] = model.Route{Method: "POST", Path: model.CooperativeMembershipRoute, Roles: "daemon", Status: 200}
	routes[14] = model.Route{Method: "POST", Path: "spaces/:space/workers/:worker/claims", Roles: "worker", Status: 200}
	routes[15] = model.Route{Method: "POST", Path: "spaces/:space/attachments", Roles: "worker", Status: 201}
	routes[16] = model.Route{Method: "POST", Path: "spaces/:space/workers/:worker/detach", Roles: "worker", Status: 202}
	routes[18] = model.Route{Method: "GET", Path: "spaces/:space/workers", Roles: "router user", Status: 200}
	routes[35] = model.Route{Method: "POST", Path: "spaces/:space/spawns", Roles: "router", Status: 202}
	routes[36] = model.Route{Method: "GET", Path: "spaces/:space/spawns/:spawn", Roles: "worker router user", Status: 200}
	routes[37] = model.Route{Method: "GET", Path: "approvals", Roles: "user", Status: 200}
	routes[38] = model.Route{Method: "POST", Path: "approvals/:spawn", Roles: "user", Status: 200}
	routes[39] = model.Route{Method: "POST", Path: "daemons/:daemon/capabilities", Roles: "daemon", Status: 200}
	routes[40] = model.Route{Method: "GET", Path: model.DaemonConnectRoute, Roles: "daemon", Status: 101}
	routes[41] = model.Route{Method: "GET", Path: "daemons/:daemon/work", Roles: "daemon", Status: 200}
	routes[42] = model.Route{Method: "POST", Path: "daemons/:daemon/receipts", Roles: "daemon", Status: 200}
	routes[43] = model.Route{Method: "POST", Path: "claims", Roles: "daemon", Status: 200}
	routes[44] = model.Route{Method: "POST", Path: "claims/:claim/events", Roles: "daemon", Status: 200}
	routes[45] = model.Route{Method: "POST", Path: "spawns/:spawn/consume", Roles: "daemon", Status: 200}
	routes[46] = model.Route{Method: "POST", Path: "tokens", Roles: "daemon", Status: 200}
	routes[52] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.LocalSessionsRoute, Roles: "user", Status: 200}
	routes[53] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.LocalSessionAttachRoute, Roles: "user", Status: 200}
	routes[54] = model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/workers", Roles: "user", Status: 200}
	routes[61] = model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "spaces/:space/spawns/:spawn", Roles: "user", Status: 200}
	routes[62] = model.Route{Method: "GET", Path: model.WorkbenchRoutePrefix + "approvals", Roles: "user", Status: 200}
	routes[63] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + "approvals/:spawn", Roles: "user", Status: 200}
	routes[66] = model.Route{Method: "POST", Path: model.RenameWorkerRoute, Roles: "user", Status: 200}
	routes[67] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.RenameWorkerRoute, Roles: "user", Status: 200}
	routes[68] = model.Route{Method: "POST", Path: model.DeleteWorkerRoute, Roles: "user", Status: 200}
	routes[69] = model.Route{Method: "POST", Path: model.WorkbenchRoutePrefix + model.DeleteWorkerRoute, Roles: "user", Status: 200}
}
