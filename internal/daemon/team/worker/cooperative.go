package worker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"

	"connie/internal/daemon/model"
	"connie/internal/daemon/prompt"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/shared"
	"connie/internal/identity"
	"connie/internal/serverapi"
)

func (d *Worker) addArtifact(ctx context.Context, b store.Binding, file, requestID string) (*model.ArtifactReceipt, error) {
	if !filepath.IsAbs(file) {
		return nil, serverapi.ErrInvalidInput
	}
	if b.Task == "" || b.Claim == "" {
		return nil, errors.New("no task claimed")
	}
	path, id := serverapi.Route("spaces", b.Space, "tasks", b.Task, "artifacts"), cmp.Or(requestID, identity.ID())
	return serverapi.DecodeResponse[model.ArtifactReceipt](serverapi.PublishArtifactWithCredential(ctx, d.resources.HTTP, path, id, d.home, file, func(send func(token string) (object, error)) (object, error) {
		return d.members.WithCredential(ctx, &b, true, send)
	}))
}

func (d *Worker) reportTask(ctx context.Context, b store.Binding, report model.TaskReport) (*model.ReportReceipt, error) {
	return d.report(&b, report, func(task bool, method, path string, payload any) (object, error) {
		return d.members.Request(ctx, &b, task, method, path, payload)
	})
}

func (d *Worker) readSessionInbox(ctx context.Context, b store.Binding, r model.InboxQuery) (*model.InboxResponse, error) {
	out, err := readInbox(b.Space, b.Worker, r, func(method, path string, body any) (object, error) {
		return d.members.Request(ctx, &b, false, method, path, body)
	})
	if err != nil || out == nil || !b.GuidancePending || r.Ack != "" {
		return out, err
	}
	out.Instructions = prompt.CooperativeGuidance(b.Space, b.Worker)
	b.GuidancePending = false
	return out, d.resources.Store.SaveBinding(d.resources.ID, b)
}

func (d *Worker) getSessionContext(ctx context.Context, b store.Binding) (*model.WorkerContext, error) {
	return serverapi.DecodeResponse[model.WorkerContext](d.members.Request(ctx, &b, false, http.MethodGet, serverapi.Route("spaces", b.Space), nil))
}

func (d *Worker) sendSessionMessage(ctx context.Context, b store.Binding, requestID, text, replyTo string) (*model.MessageReceipt, error) {
	payload := serverapi.MessagePayload(text, replyTo)
	payload["request_id"] = cmp.Or(requestID, identity.ID())
	return serverapi.DecodeResponse[model.MessageReceipt](d.members.Request(ctx, &b, false, http.MethodPost, serverapi.Route("spaces", b.Space, "router", "messages"), payload))
}

func (d *Worker) claimTask(ctx context.Context, binding store.Binding, taskID, requestID string) (*model.TaskClaim, error) {
	b := &binding
	if b.State != "attached" || b.Task != "" || !serverapi.ValidID(taskID) {
		return nil, errors.New("session unavailable for claim")
	}
	pending := b.PendingClaim != ""
	if !pending {
		b.PendingClaim, b.ClaimRequest = taskID, cmp.Or(requestID, identity.ID())
		if err := d.resources.Store.SaveBinding(d.resources.ID, *b); err != nil {
			return nil, err
		}
	}
	if b.PendingClaim != taskID {
		return nil, errors.New("another claim is pending")
	}
	item, err := d.members.RequestClaim(ctx, b)
	if err != nil {
		outcome := shared.ClaimOutcome(err)
		var fault *serverapi.HTTPError
		missing := errors.As(err, &fault) && fault.Status == http.StatusNotFound
		if outcome == "rejected" || outcome == "not_sent" && (!pending || missing) {
			b.PendingClaim, b.ClaimRequest = "", ""
			err = errors.Join(err, d.resources.Store.SaveBinding(d.resources.ID, *b))
		}
		return nil, err
	}
	task, claim := item.Task, item.Claim
	if task != b.PendingClaim || !serverapi.ValidID(claim) {
		return nil, errors.New("claim binding mismatch")
	}
	b.Task, b.Claim, b.Seq = task, claim, 0
	b.PendingClaim, b.ClaimRequest = "", ""
	if err := d.resources.Store.SaveBinding(d.resources.ID, *b); err != nil {
		return nil, err
	}
	return &item, nil
}

func (d *Worker) report(b *store.Binding, r model.TaskReport, send func(task bool, method, path string, payload any) (map[string]any, error)) (*model.ReportReceipt, error) {
	if b.Task == "" || b.Claim == "" || r.Task != "" && r.Task != b.Task {
		return nil, errors.New("no matching task claimed")
	}
	kind := r.Kind
	if !serverapi.ValidReportKind(kind) ||
		kind != "result" && r.Outcome != "" {
		return nil, serverapi.ErrInvalidInput
	}
	var payload map[string]any
	if len(b.Pending) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(b.Pending))
		decoder.UseNumber()
		if err := decoder.Decode(&payload); err != nil {
			return nil, err
		}
		if payload["kind"] != kind {
			return nil, errors.New("another report is pending")
		}
	} else {
		seq := b.Seq + 1
		if r.Seq != "" {
			want, e := strconv.ParseInt(r.Seq, 10, 64)
			if e != nil || want != seq {
				return nil, serverapi.ErrInvalidInput
			}
		}
		payload = map[string]any{"request_id": cmp.Or(r.RequestID, identity.ID()), "seq": seq, "kind": kind}
		if r.Summary != "" {
			payload["summary"] = r.Summary
		}
		if kind == "result" {
			state := cmp.Or(r.Outcome, "succeeded")
			if state != "succeeded" && state != "failed" && state != "cancelled" {
				return nil, serverapi.ErrInvalidInput
			}
			payload["evidence"] = map[string]any{"source": "self_report", "work_finished": true,
				"state": state, "task_id": b.Task, "claim_id": b.Claim, "session_id": b.Session, "membership_epoch": b.Epoch}
		}
		pending, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		b.Pending = pending
		if err := d.resources.Store.SaveBinding(d.resources.ID, *b); err != nil {
			return nil, err
		}
	}
	result, err := send(true, http.MethodPost, serverapi.Route("spaces", b.Space, "tasks", b.Task, "reports"), payload)
	if err != nil {
		return nil, err
	}
	ack, _ := result["last_seq"].(json.Number)
	sequence, err := ack.Int64()
	if err != nil || sequence < b.Seq+1 {
		return nil, errors.New("report ACK not confirmed")
	}
	b.Pending = nil
	b.Seq = sequence
	if kind == "result" {
		b.Task, b.Claim = "", ""
		if b.State == "detaching" {
			b.State = "detached"
		}
	}
	return &model.ReportReceipt{LastSeq: sequence}, d.resources.Store.SaveBinding(d.resources.ID, *b)
}

func (d *Worker) ReplyToUser(ctx context.Context, caller shared.Caller, requestID, text, replyTo string) (*model.MessageReceipt, error) {
	if text == "" || !serverapi.ValidID(replyTo) {
		return nil, serverapi.ErrInvalidInput
	}
	return shared.WithMember(d.members, caller, func(b store.Binding) (*model.MessageReceipt, error) {
		path := serverapi.Route("spaces", b.Space, "workers", b.Worker, "messages", replyTo, "replies")
		payload := map[string]any{"text": text, "request_id": cmp.Or(requestID, identity.ID())}
		return serverapi.DecodeResponse[model.MessageReceipt](d.members.Request(ctx, &b, false, http.MethodPost, path, payload))
	})
}
