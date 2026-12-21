package execution

import (
	"context"
	"errors"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
)

// ResolveWorkerTarget resolves an attached Worker and its scoped credential.
func (d *Executor) ResolveWorkerTarget(ctx context.Context, w model.Event) (model.Execution, error) {
	if w.Kind == "steer" {
		target, found, err := d.Store.GetExecution(store.Queue, w.Task)
		if err != nil || !found {
			return model.Execution{}, err
		}
		target.Spec.Credential = ""
		return target, nil
	}
	member, ok, err := d.Store.GetWorker(w.Worker)
	if err != nil || !ok || member.State != "attached" || member.Space != w.Space {
		return model.Execution{}, err
	}
	target := model.Execution{Space: w.Space, State: "running", Worker: member.ID, Spec: model.Spec{Session: member.Session, Space: w.Space}}
	if d.Host.DeferReminder(target.Spec) {
		return model.Execution{}, nil
	}
	if w.InboxWorker == "" {
		return target, nil
	}
	if w.InboxWorker != member.ID {
		return model.Execution{}, runtime.ErrBinding
	}
	token, err := d.inboxCredential(ctx, member, w.InboxEpoch)
	if err != nil {
		return model.Execution{}, err
	}
	target.Spec.Credential = token
	return target, nil
}

func (d *Executor) inboxCredential(ctx context.Context, w model.Worker, epoch int64) (string, error) {
	rt, ok := d.Host.(managed.WorkerHost)
	if !ok {
		return "", runtime.ErrUnavailable
	}
	proof, secret, err := rt.WorkerGrant(w.Session)
	if errors.Is(err, runtime.ErrBinding) && epoch > 0 {
		if err := d.resumeWorker(ctx, w); err != nil {
			return "", err
		}
		proof, secret, err = rt.WorkerGrant(w.Session)
	}
	if err != nil || !proof.Verified || !proof.Owned || proof.Session != w.Session ||
		proof.CWD != w.CWD || proof.Space != w.Space || secret == "" {
		return "", runtime.ErrUnavailable
	}
	fields := object{"role": "worker", "space_id": w.Space, "session_id": w.Session, "cwd": w.CWD, "attach_proof_hash": auth.Digest([]byte(secret))}
	if epoch > 0 {
		fields["membership_epoch"] = epoch
	}
	return d.Role(ctx, fields)
}
