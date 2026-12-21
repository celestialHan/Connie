package shared

import (
	"context"
	"errors"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/serverapi"
)

// Caller carries one source of authority. An invalid turn must never
// fall back to the local binding, even if the session ID is known.
type Caller struct {
	binding model.SessionRef
	turn    *Turn
}

type Turn struct {
	Spec        model.Spec
	Token       string
	QueueResult func(summary string) error
}

func LocalCaller(ref model.SessionRef) Caller { return Caller{binding: ref} }

// TurnCaller is constructed only from a verified runtime binding.
func TurnCaller(spec model.Spec, token string, queue func(summary string) error) Caller {
	return Caller{turn: &Turn{Spec: spec, Token: token, QueueResult: queue}}
}

func (c Caller) CurrentTurn() (Turn, bool) {
	if c.turn == nil {
		return Turn{}, false
	}
	return *c.turn, true
}

// MemberAccess keeps the binding lock and credentials inside Team.
// Only the Worker receives this capability.
type MemberAccess interface {
	WithBinding(ref model.SessionRef, run func(binding store.Binding) error) error
	WithCredential(ctx context.Context, b *store.Binding, task bool, send func(token string) (map[string]any, error)) (map[string]any, error)
	Request(ctx context.Context, b *store.Binding, task bool, method, path string, payload any) (map[string]any, error)
	RequestClaim(ctx context.Context, b *store.Binding) (model.TaskClaim, error)
}

func WithMember[T any](access MemberAccess, caller Caller, run func(binding store.Binding) (*T, error)) (*T, error) {
	if caller.turn != nil {
		return nil, runtime.ErrBinding
	}
	var result *T
	err := access.WithBinding(caller.binding, func(b store.Binding) error {
		var err error
		result, err = run(b)
		return err
	})
	return result, err
}

// ClaimNotSent distinguishes a local preflight failure from an uncertain
// response after the claim request was sent.
type ClaimNotSent struct{ Cause error }

func (e *ClaimNotSent) Error() string { return e.Cause.Error() }
func (e *ClaimNotSent) Unwrap() error { return e.Cause }

// A transport error or an unstructured proxy denial cannot prove that a
// claim failed. Keep the original ID until the Server resolves its outcome.
func ClaimOutcome(err error) string {
	var unsent *ClaimNotSent
	if errors.As(err, &unsent) {
		return "not_sent"
	}
	var fault *serverapi.HTTPError
	if errors.As(err, &fault) && fault.Code != "" {
		switch fault.Status {
		case 400, 401, 403, 404, 409, 410:
			return "rejected"
		}
	}
	return "unknown"
}
