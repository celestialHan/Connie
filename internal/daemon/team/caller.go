package team

import (
	"errors"

	"connie/internal/daemon/model"
	"connie/internal/daemon/team/internal/shared"
)

var (
	ErrSessionUnbound = errors.New("session not bound")
	ErrSessionBusy    = errors.New("session busy")
)

type Caller = shared.Caller

func LocalCaller(ref model.SessionRef) Caller { return shared.LocalCaller(ref) }

// TurnCaller requires a verified managed turn. It cannot use a local binding.
func TurnCaller(spec model.Spec, token string, queue func(summary string) error) Caller {
	return shared.TurnCaller(spec, token, queue)
}

func ClaimOutcome(err error) string { return shared.ClaimOutcome(err) }
