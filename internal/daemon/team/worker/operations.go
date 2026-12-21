package worker

import (
	"context"
	"net/http"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/shared"
	"connie/internal/serverapi"
)

func (d *Worker) GetContext(ctx context.Context, caller shared.Caller) (*model.WorkerContext, error) {
	if turn, ok := caller.CurrentTurn(); ok {
		if turn.Token == "" || turn.Spec.InboxItem != "" || !serverapi.ValidID(turn.Spec.Space) {
			return nil, runtime.ErrBinding
		}
		return serverapi.DecodeResponse[model.WorkerContext](serverapi.RequestResult(ctx, d.resources.HTTP, http.MethodGet, serverapi.Route("spaces", turn.Spec.Space), turn.Token, nil))
	}
	return shared.WithMember(d.members, caller, func(b store.Binding) (*model.WorkerContext, error) {
		return d.getSessionContext(ctx, b)
	})
}

func (d *Worker) ReadInbox(ctx context.Context, caller shared.Caller, query model.InboxQuery) (*model.InboxResponse, error) {
	if turn, ok := caller.CurrentTurn(); ok {
		return d.readTurnInbox(ctx, turn.Spec, turn.Token, query)
	}
	return shared.WithMember(d.members, caller, func(b store.Binding) (*model.InboxResponse, error) {
		result, err := d.readSessionInbox(ctx, b, query)
		if err == nil && query.Ack != "" {
			// The read is committed. A failed local wakeup still has its timer.
			_ = d.resources.Store.RecheckReminder(b.Space, b.Worker, b.Epoch)
			if d.resync != nil {
				d.resync()
			}
		}
		return result, err
	})
}

func (d *Worker) SendMessage(ctx context.Context, caller shared.Caller, requestID, text, replyTo string) (*model.MessageReceipt, error) {
	if turn, ok := caller.CurrentTurn(); ok {
		if turn.Token == "" {
			return nil, runtime.ErrBinding
		}
		return d.sendTurnMessage(ctx, turn.Spec, requestID, text, replyTo)
	}
	if text == "" || replyTo != "" && !serverapi.ValidID(replyTo) {
		return nil, serverapi.ErrInvalidInput
	}
	return shared.WithMember(d.members, caller, func(b store.Binding) (*model.MessageReceipt, error) {
		return d.sendSessionMessage(ctx, b, requestID, text, replyTo)
	})
}

func (d *Worker) AddArtifact(ctx context.Context, caller shared.Caller, file, requestID string) (*model.ArtifactReceipt, error) {
	return shared.WithMember(d.members, caller, func(b store.Binding) (*model.ArtifactReceipt, error) {
		return d.addArtifact(ctx, b, file, requestID)
	})
}

func (d *Worker) ClaimTask(ctx context.Context, caller shared.Caller, taskID, requestID string) (*model.TaskClaim, error) {
	return shared.WithMember(d.members, caller, func(b store.Binding) (*model.TaskClaim, error) {
		return d.claimTask(ctx, b, taskID, requestID)
	})
}

func (d *Worker) ReportTask(ctx context.Context, caller shared.Caller, report model.TaskReport) (*model.ReportReceipt, error) {
	if turn, ok := caller.CurrentTurn(); ok {
		if turn.Token == "" || turn.QueueResult == nil || turn.Spec.Task == "" || report.Task != "" && report.Task != turn.Spec.Task ||
			report.Kind != "result" || report.Seq != "" || report.Outcome != "" {
			return nil, serverapi.ErrInvalidInput
		}
		if err := turn.QueueResult(report.Summary); err != nil {
			return nil, err
		}
		return &model.ReportReceipt{State: "queued", Task: turn.Spec.Task}, nil
	}
	return shared.WithMember(d.members, caller, func(b store.Binding) (*model.ReportReceipt, error) {
		return d.reportTask(ctx, b, report)
	})
}
