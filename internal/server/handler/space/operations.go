package space

import (
	"net/http"
	"net/url"
	"strconv"

	"connie/internal/server/handler/request"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

func CreateSpace(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	input.Route.Status = http.StatusCreated
	action.DecodeErr = request.Decode(r, input)
	action.Operation = func(c coordination.Request) (model.Object, error) {
		if c.Input().Auth["role"] == "user" {
			return c.CreateUserSpace()
		}
		return c.CreateSpace()
	}
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func ListSpaces(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.ListSpaces
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func GetSpace(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = func(c coordination.Request) (model.Object, error) {
		if c.Input().Auth["role"] == "user" {
			return c.GetUserSpace()
		}
		return c.GetAgentSpace()
	}
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func RenameSpace(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.RenameSpace
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func DeleteSpace(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.DeleteSpace
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func decodeLogQuery(query url.Values, input *model.CollabInput) error {
	for key, values := range query {
		if len(values) != 1 {
			return model.Invalid
		}
		switch key {
		case "limit":
			limit, err := strconv.Atoi(values[0])
			if err != nil || limit < 1 || limit > 100 {
				return model.Invalid
			}
			input.LogLimit = limit
		case "after":
			after, err := strconv.ParseInt(values[0], 10, 64)
			if err != nil || after < 0 {
				return model.Invalid
			}
			input.After = after
		default:
			return model.Invalid
		}
	}
	return nil
}

func ListEvents(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.DecodeQuery(r, input, decodeLogQuery)
	action.Operation = func(c coordination.Request) (model.Object, error) {
		if c.Input().Auth["role"] == "user" {
			return c.UserLog()
		}
		return c.ListSpaceEvents()
	}
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}

func FinishProject(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = coordination.Request.FinishProject
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err == nil {
		request.WriteJSON(w, input.Route.Status, input.Result)
	}
}
