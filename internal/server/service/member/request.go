package member

import (
	"connie/internal/infra/jsonx"
	"connie/internal/server/model"
)

// Command IDs and their order are part of the persisted credential format.
// Registering a new HTTP endpoint must never expand an existing grant.
func tokenCommands(auth, request model.Object) []string {
	switch auth["role"] {
	case "router":
		return []string{
			"spaces/:space",
			model.RouterInboxRoute, model.RouterInboxItemRoute, model.RouterInboxAckRoute,
			model.WorkerMessageRoute, "spaces/:space/workers", "spaces/:space/log",
			"spaces/:space/artifacts", model.RouterReplyRoute, "spaces/:space/tasks",
			"spaces/:space/tasks/:task/steer", "spaces/:space/tasks/:task/cancel",
			"spaces/:space/decisions", "spaces/:space/finish", "spaces/:space/spawns", model.UserMessageRoute,
		}
	case "worker":
		if jsonx.Str(auth, "space_id") == "" {
			return []string{"spaces"}
		}
		if auth["attach_mode"] != "controlled" {
			return nil
		}
		if jsonx.Str(auth, "task_id") != "" {
			if !jsonx.Has(request, "attach_proof_hash") {
				// A recovered result can only be reported against its original task.
				return []string{"spaces/:space/tasks/:task/reports"}
			}
			return []string{
				model.WorkerInboxRoute, model.WorkerInboxItemRoute, model.WorkerInboxAckRoute,
				"spaces/:space/tasks/:task/reports", "spaces/:space/tasks/:task/artifacts",
				"spaces/:space/tasks/:task/artifacts/:artifact",
			}
		}
		return []string{
			"spaces/:space", model.WorkerInboxRoute, model.WorkerInboxItemRoute, model.WorkerInboxAckRoute,
			"spaces/:space/attachments", "spaces/:space/workers/:worker/detach", model.RouterMessageRoute,
		}
	}
	return nil
}
