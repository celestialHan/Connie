package dispatcher

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/team"
	"connie/internal/ipc"
	"connie/internal/serverapi"
)

// LocalControl is available only to authenticated local CLI requests.
type LocalControl struct {
	UserToken, Generation string
	Stop                  context.CancelFunc
	Ready, Connected      func() bool
}

// Only local CLI clients can invoke process management and credential operations.
func (d *Dispatcher) DispatchIPC(ctx context.Context, raw json.RawMessage) (any, int) {
	var command struct {
		Op      string             `json:"op"`
		Worker  string             `json:"worker_id"`
		Request ipc.SessionRequest `json:"request"`
	}
	if json.Unmarshal(raw, &command) != nil {
		return object{"code": "invalid_request"}, 400
	}
	switch command.Op {
	case "status":
		return object{"state": "running", "ready": d.Local.Ready() && (d.Local.Generation == "" || d.Local.Connected()), "runtime": "go", "host_mode": d.Mode,
			"host": d.Host.Probe(), "instance": d.Local.Generation, "pid": os.Getpid()}, 200
	case "shutdown":
		d.Local.Stop()
		return object{"state": "stopping", "instance": d.Local.Generation}, 200
	case "approvals":
		value, err := d.Client.HTTP.Request(ctx, http.MethodGet, serverapi.Route("approvals"), d.Local.UserToken, nil, ipc.Limit)
		if err != nil {
			return object{"code": "unavailable"}, 503
		}
		return value, 200
	case "session":
		out, err := d.dispatchSession(ctx, command.Request)
		if err != nil {
			return sessionError(err, command.Request.Operation)
		}
		return out, 200
	case "worker_status":
		status, err := d.Team.GetWorkerStatus(command.Worker)
		if err != nil {
			return object{"code": "not_ready"}, 409
		}
		return status, 200
	default:
		return object{"code": "invalid_request"}, 400
	}
}

func inboxQuery(r ipc.SessionRequest) model.InboxQuery {
	return model.InboxQuery{Item: r.Item, After: r.After, Ack: r.Ack, AckMore: r.AckMore}
}

func (d *Dispatcher) dispatchSession(ctx context.Context, r ipc.SessionRequest) (any, error) {
	if r.Mode != "" && r.Mode != "cooperative" {
		return nil, serverapi.ErrInvalidInput
	}
	ref := model.SessionRef{Origin: r.Origin, Space: r.Space, Session: r.Session}
	caller := team.LocalCaller(ref)
	switch r.Operation {
	case "attach", "collab start":
		reg := model.Registration{SessionRef: ref, CWD: r.CWD, AgentType: r.AgentType, Name: r.Name, RequestID: r.RequestID}
		if r.Operation == "collab start" {
			return d.Team.StartProject(ctx, reg, r.ProjectName)
		}
		return d.Team.AttachSession(ctx, reg)
	case "detach":
		return d.Team.DetachSession(ctx, ref)
	case "context":
		return d.Team.GetContext(ctx, caller)
	case "inbox":
		return d.Team.ReadInbox(ctx, caller, inboxQuery(r))
	case "send":
		if r.Target == "user" {
			return d.Team.ReplyToUser(ctx, caller, r.RequestID, r.Text, r.ReplyTo)
		}
		if r.Target != "" && r.Target != "router" {
			return nil, serverapi.ErrInvalidInput
		}
		return d.Team.SendMessage(ctx, caller, r.RequestID, r.Text, r.ReplyTo)
	case "claim":
		return d.Team.ClaimTask(ctx, caller, r.Task, r.RequestID)
	case "report":
		if r.Evidence != "" {
			return nil, serverapi.ErrInvalidInput
		}
		return d.Team.ReportTask(ctx, caller, model.TaskReport{
			Task: r.Task, RequestID: r.RequestID, Kind: r.Kind, Seq: r.Seq,
			Summary: r.Summary, Outcome: cmp.Or(r.Outcome, r.State),
		})
	case "artifact add":
		return d.Team.AddArtifact(ctx, caller, r.File, r.RequestID)
	default:
		return nil, serverapi.ErrInvalidInput
	}
}

func sessionError(err error, op string) (object, int) {
	status, code := 503, "unavailable"
	var fault *serverapi.HTTPError
	switch {
	case errors.Is(err, team.ErrSessionUnbound) && op == "send":
		return object{"code": "session_unbound"}, 404
	case errors.Is(err, team.ErrSessionBusy):
		return object{"code": "locked"}, 409
	case errors.As(err, &fault):
		if fault.Status >= 400 && fault.Status <= 599 {
			status = fault.Status
		}
		code = fault.Code
		if code == "" || code == "session_unbound" {
			code = "server_rejected"
		}
	case errors.Is(err, serverapi.ErrInvalidInput):
		status, code = 400, "invalid_options"
	case errors.Is(err, runtime.ErrBinding), errors.Is(err, team.ErrSessionUnbound):
		status, code = 400, "invalid_binding"
	case errors.Is(err, runtime.ErrBusy):
		status, code = 409, "conflict"
	case errors.Is(err, runtime.ErrUnavailable):
		status, code = 409, "not_ready"
	}
	response := object{"code": code}
	if op == "claim" {
		outcome := team.ClaimOutcome(err)
		response["claim_outcome"] = outcome
		if outcome == "unknown" && fault == nil && code == "unavailable" {
			response["code"] = "claim_outcome_unknown"
		}
	}
	return response, status
}
