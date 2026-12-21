// Package runtime verifies local sessions and mediates native threads and turns.
package runtime

import (
	"context"
	"errors"

	"connie/internal/daemon/runtime/adapter"
)

var (
	ErrUnavailable = errors.New("host capability unavailable")
	ErrBinding     = errors.New("host binding mismatch")
	ErrBusy        = errors.New("host input is busy")
	ErrBeforeSend  = adapter.ErrBeforeSend
	ErrRejected    = adapter.ErrRejected
)

// Service is the only runtime entry point. It has no current session.
// Each verified connection is passed explicitly so a probe or concurrent
// execution cannot change another caller's thread or sandbox.
type Service interface {
	// Native connections, threads and turns.
	OpenSession(lifetime, handshake context.Context, cfg Config) (*Session, error)
	WatchSessionExit(session *Session) <-chan struct{}
	CloseSession(session *Session)

	StartThread(ctx context.Context, session *Session, instruction string) (string, error)
	ResumeThread(ctx context.Context, session *Session, thread, instruction string) (string, error)
	ReadThreadTitle(home, thread string) string

	StartTurn(ctx context.Context, session *Session, thread, text, workspace string, images ...string) (string, error)
	SteerTurn(ctx context.Context, session *Session, thread, turn, text string) (string, error)
	InterruptTurn(ctx context.Context, session *Session, thread, turn string) error
	CheckInterruptedTurn(ctx context.Context, home, cwd, thread, turn string) bool

	// Environment readiness and authentication.
	GetEnvironmentVariables() []string
	InspectProfileDirectory(home string) (source string, err error)
	ProbeEnvironment(ctx context.Context, cfg ProbeConfig) (*Environment, Capabilities)
	GetLoginState(ctx context.Context, env *Environment) LoginState
	LoginProfile(ctx context.Context, env *Environment) error

	// Identify local agent types and sessions without opening a managed session.
	ListControlledAgentTypes() []string
	GetAgentTypeInfo(agentType string) AgentTypeInfo
	DetectSession(getenv func(key string) string) (sessionID, agentType string)
	GetCurrentSessionTitle(agentType string) string
	DiscoverSessions(ctx context.Context, query SessionQuery) ([]Candidate, error)

	// Resolve delivery targets without transferring control of external sessions.
	ResolveReminderTargets(ctx context.Context, agentType string, history Selection, sessions map[string]string) (map[string]ReminderTarget, error)
	SendReminder(ctx context.Context, target ReminderTarget, text string) error
}

type service struct{}

// Local can also be used by the CLI before the daemon starts.
func Local() Service { return service{} }
