package team

import (
	"context"
	"errors"
	"net/http"
	"os"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/sessionlock"
	"connie/internal/daemon/team/internal/shared"
	"connie/internal/identity"
	"connie/internal/serverapi"
)

// A Router replacement must wait for renewal even if its physical session changes.
func (s *service) runRenewal(ctx context.Context, target auth.RenewalTarget, renew func()) bool {
	key := sessionlock.SessionKey(target.Space, target.Session)
	if target.Router {
		key = sessionlock.LogicalKey(target.Space)
	}
	lock := s.sessions.Acquire(ctx, key)
	if lock == nil {
		return false
	}
	defer lock.ReleaseSession()
	renew()
	return true
}

func (d *service) credential(ctx context.Context, b *store.Binding, task, refresh bool) (string, error) {
	saved, _, err := d.loadMember(ctx, *b, false)
	if err != nil {
		return "", err
	}
	var taskID, claimID string
	if task {
		if !serverapi.ValidID(b.Task) || !serverapi.ValidID(b.Claim) {
			return "", runtime.ErrBinding
		}
		taskID, claimID = b.Task, b.Claim
	}
	out, err := d.memberCredential(ctx, saved, taskID, claimID, refresh)
	if err != nil {
		return "", err
	}

	if out.Token == "" || out.Epoch == "" {
		return "", errors.New("missing session credential")
	}
	return out.Token, nil
}

// Keep credentials local to the Worker, including during refresh and upload.
func (d workerAccess) WithCredential(ctx context.Context, b *store.Binding, task bool, send func(token string) (object, error)) (object, error) {
	return auth.WithCredential(func(refresh bool) (string, error) {
		return d.team.credential(ctx, b, task, refresh)
	}, send)
}

func (d workerAccess) Request(ctx context.Context, b *store.Binding, task bool, method, path string, payload any) (object, error) {
	return d.WithCredential(ctx, b, task, func(token string) (object, error) {
		return serverapi.RequestResult(ctx, d.team.client.HTTP, method, path, token, payload)
	})
}

// inboxCredential runs under the recipient session lock. Check the membership
// again after thread discovery, before issuing credentials for a notice.
func (d *service) inboxCredential(ctx context.Context, member model.Worker, refresh bool) (string, error) {
	var saved memberRecord
	if err := d.store.Transaction(func(tx *store.Tx) error {
		found, err := tx.Get(store.Sessions, "cooperative:"+member.Session, &saved)
		if err != nil {
			return err
		}
		if !found || saved.Mode != "cooperative" || saved.State != "attached" || saved.ID != member.ID || saved.Space != member.Space ||
			saved.Session != member.Session || saved.Epoch != member.Epoch || saved.CWD != member.CWD {
			return runtime.ErrBinding
		}
		return nil
	}); err != nil {
		return "", err
	}
	grant, err := d.memberCredential(ctx, saved, "", "", refresh)
	return grant.Token, err
}

func (d *service) memberCredential(ctx context.Context, w memberRecord, task, claim string, refresh bool) (auth.Credential, error) {
	fields := object{"role": "worker", "attach_mode": "cooperative", "space_id": w.Space, "session_id": w.Session,
		"membership_epoch": w.Epoch, "registration_hash": w.Hash}
	if task != "" {
		fields["task_id"], fields["claim_id"] = task, claim
	}
	return d.client.RoleCredential(ctx, fields, refresh)
}

// RequestClaim uses the persisted request ID while WithMember holds the binding.
func (d workerAccess) RequestClaim(ctx context.Context, b *store.Binding) (claim model.TaskClaim, resultErr error) {
	task, request := b.PendingClaim, b.ClaimRequest
	sent := false
	defer func() {
		if resultErr != nil && !sent {
			resultErr = &shared.ClaimNotSent{Cause: resultErr}
		}
	}()
	saved, _, err := d.team.loadMember(ctx, *b, false)
	if err != nil {
		return model.TaskClaim{}, err
	}
	if !serverapi.ValidID(task) || request == "" {
		return model.TaskClaim{}, runtime.ErrBinding
	}
	base := serverapi.Route("spaces", saved.Space, "workers", saved.ID)
	prepare := serverapi.Route("spaces", saved.Space, "tasks", task, "cooperative-prepare")
	fields := object{"session_id": saved.Session, "membership_epoch": saved.Epoch, "registration_hash": saved.Hash}
	var check struct {
		CWD string `json:"cwd"`
	}
	if err = d.team.client.Post(ctx, prepare, identity.ID(), fields, &check); err != nil {
		return model.TaskClaim{}, err
	}
	if info, err := os.Stat(check.CWD); err != nil || !info.IsDir() || check.CWD != saved.CWD {
		return model.TaskClaim{}, runtime.ErrBinding
	}
	fields["cwd"] = check.CWD
	if err = d.team.client.Post(ctx, prepare, identity.ID(), fields, nil); err != nil {
		return model.TaskClaim{}, err
	}

	claim, err = auth.WithCredential(func(refresh bool) (string, error) {
		sent = false
		grant, err := d.team.memberCredential(ctx, saved, "", "", refresh)
		return grant.Token, err
	}, func(token string) (model.TaskClaim, error) {
		sent = true
		var result model.TaskClaim
		err := d.team.client.AsRole(ctx, token, http.MethodPost, base+"/claims", request, object{"task_id": task}, &result)
		return result, err
	})
	if err != nil {
		return model.TaskClaim{}, err
	}
	if claim.Claim == "" || claim.Task != task || claim.Session != saved.Session {
		return model.TaskClaim{}, runtime.ErrBinding
	}
	return claim, nil
}
