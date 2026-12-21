package team

import (
	"context"
	"errors"
	"net/http"

	"connie/internal/daemon/model"
	"connie/internal/daemon/prompt"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/serverapi"
)

type bindingPolicy uint8

const (
	requireMember bindingPolicy = iota
	allowRegistration
	allowDetached
)

// Keep the binding check and the complete operation under the same session lock.
func (d *service) withBinding(ref model.SessionRef, policy bindingPolicy, run func(binding store.Binding) error) error {
	if !serverapi.ValidID(ref.Session) || ref.Origin != d.client.HTTP.Origin() {
		return serverapi.ErrInvalidInput
	}
	lock := d.sessions.TrySession(ref.Space, ref.Session)
	if lock == nil {
		return ErrSessionBusy
	}
	defer lock.ReleaseSession()
	b, err := d.store.ReadBinding(d.home, d.client.ID, ref.Session)
	if err != nil || b.Session != "" && (b.Origin != ref.Origin || b.Session != ref.Session || b.Mode != "cooperative") {
		return runtime.ErrBinding
	}
	if policy != allowRegistration {
		if b.Worker == "" || b.Space == "" || b.State == "detached" && policy != allowDetached {
			return ErrSessionUnbound
		}
		if ref.Space != "" && ref.Space != b.Space {
			return serverapi.ErrInvalidInput
		}
		lock.BindSpace(b.Space)
	}
	return run(b)
}

// bindingView intentionally omits registration material and pending requests.
func bindingView(b store.Binding) *model.SessionBinding {
	view := &model.SessionBinding{Session: b.Session, Space: b.Space, Worker: b.Worker, State: b.State, Mode: b.Mode, Epoch: b.Epoch}
	if b.Mode == "cooperative" && b.State == "attached" {
		view.Instructions = prompt.CooperativeGuidance(b.Space, b.Worker)
	}
	return view
}

func (d *service) detachSession(ctx context.Context, b store.Binding) (*model.SessionBinding, error) {
	memberPath := serverapi.Route("spaces", b.Space, "workers", b.Worker)
	if b.State == "detached" {
		return bindingView(b), nil
	}
	if b.PendingClaim != "" {
		return nil, errors.New("claim response is pending")
	}
	out, err := serverapi.DecodeResponse[model.SessionBinding](workerAccess{d}.Request(ctx, &b, false, http.MethodPost, memberPath+"/detach", object{"request_id": b.Request + ":detach"}))
	if err != nil {
		return nil, err
	}
	state := out.State
	if state != "detached" && state != "detaching" {
		return nil, errors.New("detach was not confirmed")
	}
	b.State = state
	return out, d.store.SaveBinding(d.client.ID, b)
}

// workerAccess is passed only to the Worker. It cannot register or replace a member.
type workerAccess struct{ team *service }

func (d workerAccess) WithBinding(ref model.SessionRef, run func(binding store.Binding) error) error {
	return d.team.withBinding(ref, requireMember, run)
}
