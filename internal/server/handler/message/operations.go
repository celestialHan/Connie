package message

import (
	"net/http"
	"net/url"
	"strconv"

	"connie/internal/server/handler/request"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

func SendMessage(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	var decodeErr error
	if request.ContentType(r, "multipart/form-data") {
		decodeErr = model.Invalid
		if request.IdentityEncoding(r) {
			decodeErr = decodeMessageMultipart(r, input)
		}
	} else {
		decodeErr = request.Decode(r, input)
	}
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = decodeErr
	action.Operation = coordination.Request.UserMessage
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func SendUserMessage(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.SendUserMessage
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ReplyToMessage(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.RouterReply
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func SendRouterMessage(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.SendRouterMessage
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func SendWorkerMessage(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.SendWorkerMessage
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func decodeInboxQuery(query url.Values, input *model.CollabInput) error {
	if len(query) == 0 {
		return nil
	}
	if len(query) != 1 {
		return model.Invalid
	}
	if len(query["view"]) == 1 {
		view := query.Get("view")
		if view != "summary" && (view != "unread" || input.Params["item"] != "") {
			return model.Invalid
		}
		input.InboxView = view
		return nil
	}
	if len(query["after"]) != 1 || (input.Route.Path != model.RouterInboxRoute && input.Route.Path != model.WorkerInboxRoute) {
		return model.Invalid
	}
	after, err := strconv.ParseInt(query.Get("after"), 10, 64)
	if err != nil || after < 0 {
		return model.Invalid
	}
	input.After = after
	return nil
}

func ListInbox(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = input.Route.Roles + "_inbox"
	action.DecodeErr = request.DecodeQuery(r, input, decodeInboxQuery)
	action.Operation = coordination.Request.ListInbox
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func GetInboxItem(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = input.Route.Roles + "_inbox"
	action.DecodeErr = request.DecodeQuery(r, input, decodeInboxQuery)
	action.Operation = coordination.Request.GetInboxItem
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func AcknowledgeInbox(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = input.Route.Roles + "_inbox"
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.AcknowledgeInbox
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ReplyToInboxItem(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.UserMessage
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func RequestDecision(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.RequestDecision
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func GetEvents(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "work"
	action.DecodeErr = request.DecodeQuery(r, input, decodeEventQuery)
	action.Operation = coordination.Request.Events
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func SendReceipt(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Trace.Operation = "delivery_receipt"
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.DeliveryReceipt
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func decodeEventQuery(query url.Values, input *model.CollabInput) error {
	for key, values := range query {
		if len(values) != 1 || (key != "after" && key != "cursor" && key != "limit") {
			return model.Invalid
		}
	}
	if query.Has("cursor") {
		page := query.Get("cursor")
		if query.Has("after") || page == "" || len(page) > 2048 {
			return model.Invalid
		}
		input.EventPage = page
	}
	if query.Has("limit") {
		limit, err := strconv.Atoi(query.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return model.Invalid
		}
		input.EventLimit = limit
	}
	if query.Has("after") {
		after, err := strconv.ParseInt(query.Get("after"), 10, 64)
		if err != nil || after < 0 {
			return model.Invalid
		}
		input.After = after
	}
	return nil
}

func ReplyToWorkerMessage(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusAccepted
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.WorkerReply
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}
