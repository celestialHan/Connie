package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"connie/internal/daemon/runtime"
	"connie/internal/daemon/team"
	"connie/internal/protocol/devicerpc"
	"connie/internal/serverapi"
)

// Keep device requests separate from local IPC, including for loopback servers.
func (d *Dispatcher) DispatchRemote(ctx context.Context, access *serverapi.DeviceAccess, cmd devicerpc.Request) (any, int) {
	if ctx.Err() != nil {
		return object{"code": "unavailable"}, 503
	}
	if access == nil {
		return object{"code": "forbidden"}, 403
	}

	switch cmd.Method {
	case "list_local_sessions", "attach_local_session":
		if !access.Allows("sessions") {
			return object{"code": "forbidden"}, 403
		}
		if cmd.Space == "" || (cmd.Method == "attach_local_session") != (cmd.Session != "") {
			return object{"code": "invalid_request"}, 400
		}
		if cmd.Method == "list_local_sessions" {
			items, err := d.Team.ListLocalSessions(ctx, cmd.Space)
			if err != nil {
				return object{"code": "not_ready"}, 409
			}
			return object{"items": items}, 200
		}
		member, err := d.Team.AttachLocalSession(ctx, cmd.Space, cmd.Session)
		switch {
		case errors.Is(err, runtime.ErrBusy):
			return object{"code": "binding_conflict"}, 409
		case errors.Is(err, team.ErrSessionNotFound):
			return object{"code": "session_not_found"}, 404
		case err != nil:
			return object{"code": "not_ready"}, 409
		}
		return object{"session_id": member.Session, "worker_id": member.ID, "state": member.State}, 200
	case "approval":
		if !access.Allows("approvals") || access.Google != cmd.OwnerVerified {
			return object{"code": "forbidden"}, 403
		}
		return d.handleApproval(ctx, cmd)
	}
	if !access.Google {
		return object{"code": "forbidden"}, 403
	}
	agentType, action := resolveProfileAction(cmd.Method)
	if action == "" {
		if !access.Local {
			return object{"code": "forbidden"}, 403
		}
		return object{"code": "invalid_request"}, 400
	}
	if !access.Allows(agentType) {
		return object{"code": "forbidden"}, 403
	}
	return d.handleProfile(ctx, cmd, agentType, action)
}

func resolveProfileAction(method string) (string, string) {
	for _, agentType := range runtime.Local().ListControlledAgentTypes() {
		action, ok := strings.CutPrefix(method, agentType+"_")
		if !ok {
			continue
		}
		switch action {
		case "settings", "save", "scan", "history", "status", "login":
			return agentType, action
		}
	}
	return "", ""
}

func (d *Dispatcher) handleProfile(ctx context.Context, cmd devicerpc.Request, agentType, action string) (any, int) {
	profiles := d.Device.Profiles()
	switch action {
	case "history":
		// Only the authorized settings picker can enumerate titles outside
		// the current attachment selection. Never return paths or raw IDs.
		items, err := runtime.Local().DiscoverSessions(ctx, runtime.SessionQuery{
			AgentType: agentType, History: runtime.Selection{Mode: "all"},
		})
		if err != nil {
			return object{"code": "unavailable"}, 503
		}
		history := make(map[string]string, len(items))
		for _, item := range items {
			history[item.ID] = item.Title
		}
		return object{"history": history}, 200
	case "save", "scan":
		var raw []byte
		if action == "save" {
			if len(cmd.Settings) == 0 {
				return object{"code": "invalid_request"}, 400
			}
			raw = cmd.Settings
		}
		if err := profiles.Update(raw, cmd.Revision, d.Changed); err != nil {
			if errors.Is(err, team.ErrStalePolicy) {
				return object{"code": "profile_stale"}, 409
			}
			return object{"code": "profile_conflict"}, 409
		}
		return object{"busy": true}, 200
	case "settings":
		settings, err := profiles.Settings(cmd.Space)
		if err != nil {
			return object{"code": "unavailable"}, 503
		}
		return settings, 200
	case "status", "login":
		if action == "login" {
			profiles.LoginMissing(d.Changed)
		}
		role, busy := profiles.LoginStatus()
		return object{agentType + "_login": role, "signing_in": busy}, 200
	default:
		return object{"code": "invalid_request"}, 400
	}
}

func (d *Dispatcher) handleApproval(ctx context.Context, cmd devicerpc.Request) (any, int) {
	var a struct {
		Action  string `json:"action"`
		ID      string `json:"id"`
		Request string `json:"request_id"`
		Binding string `json:"binding_hash"`
	}
	if json.Unmarshal(cmd.Approval, &a) != nil || (cmd.Space == "" && a.Action != "spawn" && a.Action != "spawn_remember") {
		return object{"code": "invalid_request"}, 400
	}
	if a.Action == "status" {
		return d.Device.RouterApprovalStatus(cmd.Space), 200
	}
	if a.ID == "" || a.Request == "" {
		return object{"code": "invalid_request"}, 400
	}
	// Only the paired Server can attest to the owner, never the approval body.
	owner := cmd.OwnerVerified
	if !owner && a.Action != "reject" && a.Action != "revoke_session" {
		return object{"code": "forbidden"}, 403
	}
	if ctx.Err() != nil {
		return object{"code": "unavailable"}, 503
	}
	switch a.Action {
	case "approve", "approve_session", "reject", "revoke_session":
		state, err := d.Device.DecideCommand(cmd.Space, a.ID, a.Action, owner)
		if errors.Is(err, runtime.ErrBinding) {
			return object{"code": "expired"}, 410
		}
		if err != nil {
			return object{"code": "forbidden"}, 403
		}
		return object{"state": state}, 200
	case "spawn", "spawn_remember":
		if a.Binding == "" {
			return object{"code": "invalid_request"}, 400
		}
	case "enable_spawn":
		if a.ID != cmd.Space {
			return object{"code": "invalid_request"}, 400
		}
	default:
		return object{"code": "invalid_request"}, 400
	}
	return object{"state": "verified"}, 200
}
