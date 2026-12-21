package worker

import (
	"context"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/team/internal/shared"
)

// A membership notice only authorizes scheduling a read. The current
// binding is checked again before issuing a credential for that read.
func (d *Worker) handleNotice(ctx context.Context, w model.Event) (shared.Delivery, error) {
	if w.Kind != shared.CooperativeNotice || w.Daemon != d.resources.ID || w.InboxEpoch < 1 || w.InboxWorker == "" || w.Space == "" {
		return shared.Delivery{}, runtime.ErrBinding
	}
	return shared.Delivery{Kind: shared.Reminder}, nil
}

func (d *Worker) HandleInboxEvent(ctx context.Context, w model.Event) (shared.Delivery, error) {
	switch w.Kind {
	case shared.CooperativeNotice:
		return d.handleNotice(ctx, w)
	case "spawn":
		return shared.Delivery{}, runtime.ErrBinding
	case "task":
		return shared.Delivery{}, d.executor.StartTask(ctx, w)
	case "cancel":
		// Cancellation can also carry a message after execution has stopped.
		if err := d.executor.CancelTask(ctx, w); err != nil || w.TargetRole != "worker" {
			return shared.Delivery{}, err
		}
	}
	caps := d.host.Probe()
	if !caps.Exclusive {
		if caps.State == "degraded" {
			return shared.Delivery{}, runtime.ErrUnavailable
		}
		return shared.Delivery{Kind: shared.Unsupported}, nil
	}
	target, err := d.executor.ResolveWorkerTarget(ctx, w)
	if err != nil || target.State != "running" || target.CredentialPending {
		return shared.Delivery{}, err
	}
	spec := target.Spec
	spec.Worker = target.Worker
	input := runtime.Input{Text: w.Text, Steer: w.Kind == "steer"}
	var first int64
	if w.InboxWorker != "" {
		token := spec.Credential
		if w.Kind == "steer" {
			grant, err := d.resources.WorkerCredential(ctx, d.host, target)
			if err != nil {
				return shared.Delivery{}, err
			}
			token = grant.Token
		}
		summary, err := d.resources.Summary(ctx, token, w.Space, w.InboxWorker, w.ID)
		if err != nil {
			return shared.Delivery{}, err
		}
		if !summary.Unread {
			return shared.Delivery{}, d.resources.MarkRead(w)
		}
		spec.InboxItem = w.ID
		if w.Kind == "message" && w.SenderRole == "user" && spec.Task == "" {
			spec.ReplyMessageID = w.ID
			spec.MemberEpoch = w.InboxEpoch
		}
		if input.Steer {
			// A targeted change to a running task must reach that turn.
			input.Text = shared.WorkerReminderHeader(&w) + " Read this change with connie inbox --item " + w.ID + "."
		} else {
			input.Text = shared.WorkerReminder(&w, summary.Count)
		}
		if w.Kind != "cancel" && !input.Steer {
			first = summary.First
		}
	}
	delivery := shared.NewDirectDelivery(d.host, w, spec, input)
	delivery.FirstUnread = first
	return delivery, nil
}
