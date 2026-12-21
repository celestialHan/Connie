package member

import (
	"net/http"

	"connie/internal/server/handler/request"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

func RegisterSession(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "cooperative_register"
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.CooperativeRegistration
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func CheckMembership(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "cooperative_status"
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.CooperativePrepare
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func AttachWorker(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusCreated
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.Attach
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func DetachWorker(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.Detach
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ListWorkers(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = func(c coordination.Request) (model.Object, error) {
		if c.Input().Auth["role"] == "user" {
			return c.UserWorkers(c.Input().Params["space"])
		}
		return c.ListAgentWorkers()
	}
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func RequestSpawn(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "request_spawn"
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.RequestSpawn
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func GetSpawn(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.GetSpawn
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func RedeemSpawn(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "consume"
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.RedeemSpawn
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func RenameRouter(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.RenameRouter
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func RenameWorker(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.RenameWorker
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func DeleteWorker(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.DeleteWorker
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ReportCapabilities(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.ReportCapabilities
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func IssueToken(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "issue_token"
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.Issue
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}
