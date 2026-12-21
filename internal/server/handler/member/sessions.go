package member

import (
	"net/http"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/protocol/devicerpc"
	"connie/internal/server/handler/agent"
	"connie/internal/server/handler/request"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

func ListLocalSessions(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor, client agent.Client) {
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
	if !jsonx.Shape(input.Body, map[string]jsonx.Rule{"request_id": protocol.ValidID}, nil) {
		input.Trace.Err = model.Invalid
		return
	}
	result, status := client.Call(r.Context(), devicerpc.Request{
		Method: "list_local_sessions", Space: input.Params["space"],
	})
	if status != http.StatusOK {
		input.Trace.Err = sessionError(result)
		return
	}
	request.WriteJSON(w, input.Route.Status, result)
}

func AttachLocalSession(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor, client agent.Client) {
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
	required := map[string]jsonx.Rule{"request_id": protocol.ValidID, "session_id": protocol.ValidID}
	sessionID := jsonx.Str(input.Body, "session_id")
	if !jsonx.Shape(input.Body, required, nil) || !coordination.NewRules().ValidLogicalSession(sessionID) {
		input.Trace.Err = model.Invalid
		return
	}
	result, status := client.Call(r.Context(), devicerpc.Request{
		Method: "attach_local_session", Space: input.Params["space"], Session: sessionID,
	})
	if status != http.StatusOK {
		input.Trace.Err = sessionError(result)
		return
	}
	request.WriteJSON(w, input.Route.Status, result)
}

func sessionError(result model.Object) error {
	switch jsonx.Str(result, "code") {
	case "session_not_found":
		return model.NotFound
	case "binding_conflict":
		return coordination.BindingConflict
	default:
		return model.NotReady
	}
}
