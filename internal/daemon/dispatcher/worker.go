package dispatcher

import (
	"context"
	"net/http"

	"connie/internal/daemon/model"
	"connie/internal/daemon/team"
	"connie/internal/ipc"
)

// A managed Worker may act only as the member or task bound to its live
// turn. Never pass its key to the local user or cooperative session handler.
func (d *Dispatcher) DispatchWorkerCLI(ctx context.Context, key string, req ipc.SessionRequest) (any, int) {
	host, ok := d.Host.(team.WorkerCLI)
	if !ok {
		return object{"code": "unauthorized"}, http.StatusForbidden
	}
	proof, token, ok := host.WorkerShellBinding(key)
	if !ok || token == "" || proof.Space == "" || proof.Worker == "" ||
		req.Session != "" && req.Session != proof.Session || req.Space != "" && req.Space != proof.Space ||
		req.Task != "" && req.Task != proof.Task {
		return object{"code": "unauthorized"}, http.StatusForbidden
	}
	caller := team.TurnCaller(proof.Spec, token, func(summary string) error {
		return host.QueueWorkerReport(key, proof, summary)
	})
	var out any
	var err error
	switch req.Operation {
	case "inbox":
		if req.Ack != "" && (req.Item != "" || req.After != "") || req.Ack == "" && len(req.AckMore) != 0 {
			return object{"code": "invalid_request"}, http.StatusBadRequest
		}
		out, err = d.Team.ReadInbox(ctx, caller, inboxQuery(req))
		if err == nil && req.Ack != "" && d.Resync != nil {
			d.Resync()
		}
	case "context":
		if proof.InboxItem != "" {
			out, err = d.Team.ReadInbox(ctx, caller, model.InboxQuery{Item: proof.InboxItem})
		} else {
			out, err = d.Team.GetContext(ctx, caller)
		}
	case "send":
		if req.Target != "" && req.Target != "router" || req.Text == "" || req.RequestID == "" {
			return object{"code": "invalid_request"}, http.StatusBadRequest
		}
		out, err = d.Team.SendMessage(ctx, caller, req.RequestID, req.Text, req.ReplyTo)
	case "report":
		if req.Kind != "result" || req.Outcome != "" || req.State != "" || req.Evidence != "" || req.Seq != "" || proof.Task == "" {
			return object{"code": "invalid_request"}, http.StatusBadRequest
		}
		out, err = d.Team.ReportTask(ctx, caller, model.TaskReport{Task: req.Task, Kind: req.Kind, Seq: req.Seq, Summary: req.Summary, Outcome: req.Outcome})
	default:
		return object{"code": "invalid_request"}, http.StatusBadRequest
	}
	if err != nil {
		return sessionError(err, req.Operation)
	}
	return out, http.StatusOK
}
