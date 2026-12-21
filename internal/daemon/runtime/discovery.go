package runtime

import (
	"context"
	"os"
	"slices"

	"connie/internal/daemon/runtime/adapter"
)

// AgentTypeInfo describes provider support, independent of local readiness.
type AgentTypeInfo struct {
	Name               string
	SupportsControlled bool
	SupportsReminder   bool
}

// SessionQuery limits discovery to one agent type when specified.
// History selects the managed transcripts that the caller may expose.
type SessionQuery struct {
	AgentType string
	History   Selection
}

type Candidate = adapter.Candidate

type Selection struct {
	Mode  string   `json:"mode"`
	Names []string `json:"names,omitempty"`
}

func (s Selection) Allows(name string) bool {
	return s.Mode == "all" || s.Mode == "selected" && slices.Contains(s.Names, name)
}

// A provider can identify a local session without being able to run or control it.
type provider interface {
	GetAgentType() string
	HomeEnv() string
	NativeID(getenv func(key string) string) string
	Source(userHome, configured string) adapter.Source
}

type profileProvider interface {
	provider
	BinaryEnv() string
}

type titleProvider interface {
	GetCurrentSessionTitle() string
}

// Registration makes controlled execution an explicit opt-in. Detection
// prefers the innermost CLI over inherited thread IDs.
type providerEntry struct {
	provider
	controlled bool
}

var providers = []providerEntry{
	{provider: adapter.ClaudeCode{}},
	{provider: adapter.Trae{}},
	{provider: codex{}, controlled: true},
}

func lookup(agentType string) providerEntry {
	if agentType == "" {
		agentType = DefaultAgentType
	}
	for _, p := range providers {
		if p.GetAgentType() == agentType {
			return p
		}
	}
	return providerEntry{}
}

// CLI registrations and older cooperative bindings may omit the agent type.
const DefaultAgentType = adapter.DefaultAgentType

func (service) ListControlledAgentTypes() []string {
	types := make([]string, 0, len(providers))
	for _, p := range providers {
		if p.controlled {
			types = append(types, p.GetAgentType())
		}
	}
	return types
}

func (service) GetAgentTypeInfo(agentType string) AgentTypeInfo {
	p := lookup(agentType)
	if p.provider == nil {
		return AgentTypeInfo{}
	}
	_, reminders := p.provider.(reminderProvider)
	return AgentTypeInfo{
		Name: p.GetAgentType(),
		// Legacy session defaults must never authorize a new launch.
		SupportsControlled: agentType != "" && p.controlled,
		SupportsReminder:   reminders,
	}
}

func (service) DetectSession(getenv func(key string) string) (string, string) {
	for _, p := range providers {
		if id := adapter.SessionID(p.GetAgentType(), p.NativeID(getenv)); id != "" {
			return id, p.GetAgentType()
		}
	}
	return "", ""
}

func (service) GetCurrentSessionTitle(agentType string) string {
	if p, ok := lookup(agentType).provider.(titleProvider); ok {
		return p.GetCurrentSessionTitle()
	}
	return ""
}

func (service) DiscoverSessions(ctx context.Context, query SessionQuery) ([]Candidate, error) {
	user, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return discoverSessions(ctx, user, os.Getenv, query), nil
}

func discoverSessions(ctx context.Context, user string, getenv func(key string) string, query SessionQuery) []Candidate {
	sources := make([]adapter.Source, 0, len(providers))
	for _, p := range providers {
		if query.AgentType != "" && query.AgentType != p.GetAgentType() {
			continue
		}
		source := p.Source(user, getenv(p.HomeEnv()))
		source.AgentType = p.GetAgentType()
		if p.controlled {
			if query.History.Mode == "off" {
				source.Root = ""
			}
			source.Allow = query.History.Allows
		}
		sources = append(sources, source)
	}
	return adapter.Discover(ctx, sources)
}

type codex struct{ adapter.Codex }

func (codex) BinaryEnv() string { return adapter.CodexBinaryEnv }

func (p codex) GetCurrentSessionTitle() string {
	dir := os.Getenv(p.HomeEnv())
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = adapter.CodexHome(home, "")
	}
	return codexThreadName(dir, p.NativeID(os.Getenv))
}
