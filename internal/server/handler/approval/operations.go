package approval

import (
	"encoding/json"
	"net/http"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/protocol/devicerpc"
	"connie/internal/server/handler/agent"
	"connie/internal/server/handler/request"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

func ListApprovals(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.Approvals
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ResolveSpawn(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor, client agent.Client) {
	input.Trace.Operation = "approval"
	approve(w, r, input, action, execute, client, authorizeSpawn, coordination.Request.ResolveSpawn)
}

func DisableAutoApproval(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = func(c coordination.Request) (model.Object, error) {
		return c.SetSpawnAutoApproval(false)
	}
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func RequestCommandApproval(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "worker_command_approval_notice"
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.NoticeWorkerCommandApproval
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func EnableAutoApproval(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor, client agent.Client) {
	approve(w, r, input, action, execute, client, authorizeAutoApproval, func(c coordination.Request) (model.Object, error) {
		return c.SetSpawnAutoApproval(true)
	})
}

type approvalCheck func(input *model.CollabInput, r *http.Request, client agent.Client, localUser bool) (model.Object, int, error)

func approve(
	w http.ResponseWriter, r *http.Request, input *model.CollabInput,
	action coordination.Action, execute request.Executor, client agent.Client,
	verify approvalCheck, op coordination.Operation,
) {
	decodeErr := request.Decode(r, input)
	if decodeErr == nil {
		body, status, err := verify(input, r, client, action.LocalUser)
		if err != nil || status != 0 {
			input.Trace.Stage, input.Trace.Err = "authorize", err
			if status != 0 {
				input.Route.Status = status
				request.WriteJSON(w, status, body)
			}
			return
		}
	}
	action.DecodeErr = decodeErr
	action.Operation = op
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func sendApproval(client agent.Client, r *http.Request, space string, body model.Object) (model.Object, int) {
	ctx := r.Context()
	if client.Login != nil {
		result, status := client.Login.RequireSession(r)
		if status != 200 {
			return result, status
		}
	} else {
		switch body["action"] {
		case "status", "reject", "revoke_session":
		default:
			return model.Object{"code": "forbidden"}, http.StatusForbidden
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return model.Object{"code": "invalid_request"}, 400
	}
	return client.Call(ctx, devicerpc.Request{Method: "approval", Space: space, Approval: raw, OwnerVerified: client.Login != nil})
}

// Verify managed spawn grants before entering the SQLite transaction. The normal
// transaction still checks ownership, binding hash, expiry and idempotency.
func authorizeSpawn(c *model.CollabInput, r *http.Request, client agent.Client, localUser bool) (model.Object, int, error) {
	if localUser && !jsonx.Shape(c.Body, map[string]jsonx.Rule{
		"decision": jsonx.Enum("approve", "reject"), "request_id": protocol.ValidID, "binding_hash": jsonx.Text,
	}, map[string]jsonx.Rule{"auto_approve_spawn": jsonx.Boolean}) {
		return nil, 0, model.Invalid
	}
	if c.Body["decision"] != "approve" {
		return nil, 0, nil
	}
	op := model.Object{"request_id": c.Body["request_id"], "action": "spawn"}
	if c.Body["auto_approve_spawn"] == true {
		op["action"] = "spawn_remember"
	}
	// The canonical binding hash includes the project, Worker, cwd and deadline.
	op["id"], op["binding_hash"] = c.Params["spawn"], c.Body["binding_hash"]

	return verifySpawn(c, r, client, localUser, op)
}

func authorizeAutoApproval(c *model.CollabInput, r *http.Request, client agent.Client, localUser bool) (model.Object, int, error) {
	op := model.Object{"request_id": c.Body["request_id"], "action": "enable_spawn", "id": c.Params["space"]}
	return verifySpawn(c, r, client, localUser, op)
}

func verifySpawn(c *model.CollabInput, r *http.Request, client agent.Client, localUser bool, op model.Object) (model.Object, int, error) {
	if client.Call == nil {
		if localUser {
			return nil, 0, model.Forbidden
		}
		return nil, 0, nil // Independently deployed Server uses explicit user credentials.
	}
	if !localUser {
		return nil, 0, model.Forbidden
	}
	result, status := sendApproval(client, r, c.Params["space"], op)
	if status == http.StatusOK {
		if result["state"] != "verified" {
			return nil, 0, model.Forbidden
		}
		c.SpawnVerified = true
		return nil, 0, nil
	}
	return result, status, nil
}

func GetRouterApproval(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor, client agent.Client) {
	if !action.LocalUser || client.Call == nil {
		input.Trace.Err = model.Forbidden
		return
	}
	action.DecodeErr = request.Decode(r, input)
	action.AuthorizeOnly = true
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err != nil {
		return
	}
	result, status := sendApproval(client, r, input.Params["space"], model.Object{"action": "status"})
	input.Route.Status = status
	request.WriteJSON(w, status, result)
}

func DecideRouterApproval(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor, client agent.Client) {
	if !action.LocalUser || client.Call == nil {
		input.Trace.Err = model.Forbidden
		return
	}
	action.DecodeErr = request.Decode(r, input)
	action.AuthorizeOnly = true
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err != nil {
		return
	}
	required := map[string]jsonx.Rule{
		"request_id": protocol.ValidID, "id": protocol.ValidID,
		"action": jsonx.Enum("approve", "approve_session", "reject", "revoke_session"),
	}
	if !jsonx.Shape(input.Body, required, nil) {
		input.Trace.Err = model.Invalid
		return
	}
	result, status := sendApproval(client, r, input.Params["space"], input.Body)
	input.Route.Status = status
	request.WriteJSON(w, status, result)
}
