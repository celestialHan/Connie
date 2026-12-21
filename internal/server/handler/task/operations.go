package task

import (
	"net/http"

	"connie/internal/infra/jsonx"
	"connie/internal/server/handler/request"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

func PrepareTask(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "cooperative_prepare"
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.CooperativePrepare
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ClaimTask(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "cooperative_claim"
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.ClaimWorkerTask
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ListArtifacts(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.ListArtifacts
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ListTasks(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.ListTasks
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func GetTask(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.GetTask
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func CreateTask(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.Dispatch
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func SteerTask(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.SteerTask
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func CancelTask(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "cancel"
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.CancelTask
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ReportTask(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "report"
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.Report
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func RegisterArtifact(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusCreated
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.RegisterArtifact
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func UploadArtifact(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusNoContent
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.UploadArtifact
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ClaimWork(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "claim"
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.Claim
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ReportClaimEvent(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	decodeErr := request.Decode(r, input)
	input.Trace.Operation = claimEventOperation(input.Body)
	action.DecodeErr = decodeErr
	action.Operation = coordination.Request.ClaimEvent
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func claimEventOperation(body model.Object) string {
	switch jsonx.Str(body, "kind") {
	case "started", "bound":
		return "start"
	case "stopped", "cancel_ack":
		return "stop"
	case "reconcile", "resumed", "unknown", "failed":
		return "reconcile"
	}
	return "claim_event"
}
