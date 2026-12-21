package worker

import (
	"context"
	"net/http"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/serverapi"
)

// Use the turn credential even for a specific item. A task grant must never
// fall back to a membership grant to read another task or its messages.
func (d *Worker) readTurnInbox(ctx context.Context, spec model.Spec, token string, query model.InboxQuery) (*model.InboxResponse, error) {
	if token == "" || !serverapi.ValidID(spec.Space) || !serverapi.ValidID(spec.Worker) {
		return nil, runtime.ErrBinding
	}
	return readInbox(spec.Space, spec.Worker, query, func(method, path string, body any) (object, error) {
		return serverapi.RequestResult(ctx, d.resources.HTTP, method, path, token, body)
	})
}

func (d *Worker) sendTurnMessage(ctx context.Context, spec model.Spec, requestID, text, replyTo string) (*model.MessageReceipt, error) {
	if !serverapi.ValidID(spec.Session) || !serverapi.ValidID(spec.Space) || spec.Worker == "" {
		return nil, runtime.ErrBinding
	}
	w, found, err := d.resources.Store.GetWorker(spec.Worker)
	if err != nil {
		return nil, err
	}
	if !found || w.Session != spec.Session || w.Space != spec.Space {
		return nil, runtime.ErrBinding
	}
	rt, ok := d.host.(managed.WorkerGrants)
	if !ok {
		return nil, runtime.ErrUnavailable
	}
	proof, secret, err := rt.WorkerGrant(spec.Session)
	if err != nil || !proof.Verified || proof.CWD != w.CWD || proof.Space != w.Space || secret == "" {
		return nil, runtime.ErrBinding
	}
	token, err := d.resources.Role(ctx, object{"role": "worker", "space_id": w.Space, "session_id": w.Session, "cwd": w.CWD, "attach_proof_hash": auth.Digest([]byte(secret))})
	if err != nil {
		return nil, err
	}
	if text == "" || requestID == "" || replyTo != "" && !serverapi.ValidID(replyTo) {
		return nil, runtime.ErrBinding
	}
	body := object{"text": text}
	if replyTo != "" {
		body["item_id"] = replyTo
	}
	var result model.MessageReceipt
	err = d.resources.AsRole(ctx, token, http.MethodPost, serverapi.Route("spaces", w.Space, "router", "messages"), requestID, body, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}
