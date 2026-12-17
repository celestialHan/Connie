package daemon

import (
	"context"
	"errors"
	"os"
	"strconv"

	"connie/internal/local/agentadapter"
	"connie/internal/local/host"
	"connie/internal/local/identity"
	"connie/internal/local/localstore"
	"connie/internal/pkg/privatefs"
)

type localSessionItem struct {
	agentadapter.Candidate
	Availability string `json:"availability"`
}

func (d *Daemon) localSessions(ctx context.Context, home string, c sessionCommand) (any, int) {
	if !d.Ready() {
		return object{"code": "not_ready"}, 409
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return object{"code": "not_ready"}, 409
	}
	policy, err := host.LoadPolicy(home)
	if err != nil {
		return object{"code": "not_ready"}, 409
	}
	items := agentadapter.DiscoverFiltered(ctx, userHome, os.Getenv("CODEX_HOME"), os.Getenv("CLAUDE_CONFIG_DIR"), os.Getenv("TRAECLI_HOME"), &agentadapter.CodexAccess{Disabled: policy.History.Mode == "off", Allow: policy.History.Allows})
	if c.Op == "list_local_sessions" {
		list := make([]localSessionItem, 0, len(items))
		for _, candidate := range items {
			list = append(list, localSessionItem{Candidate: candidate,
				Availability: d.localSessionAvailability(ctx, home, c.Space, candidate.ID)})
		}
		return object{"items": list}, 200
	}
	for _, candidate := range items {
		if candidate.ID != c.Session {
			continue
		}
		member, err := d.attachLocalSession(ctx, home, c.Space, candidate)
		if errors.Is(err, host.ErrBusy) || errors.Is(err, privatefs.ErrLocked) {
			return object{"code": "binding_conflict"}, 409
		}
		if err != nil {
			return object{"code": "not_ready"}, 409
		}
		return object{"session_id": member.Session, "worker_id": member.ID,
			"state": member.State}, 200
	}
	return object{"code": "session_not_found"}, 404
}

func (d *Daemon) localSessionAvailability(ctx context.Context, home, space, session string) string {
	binding, err := localstore.ReadBinding(home, d.ID, session)
	if err != nil || binding.Session == "" || binding.State == "detached" {
		return "available"
	}
	if (binding.State == "attached" || binding.State == "detaching") && binding.Session == session {
		member, err := d.localBindingMembership(ctx, binding)
		if err == nil && member.State == "detached" {
			return "available"
		}
	}
	if binding.Space == space {
		if binding.State == "pending_attach" {
			return "available"
		}
		return "attached_to_current"
	}
	return "bound_to_other"
}

func (d *Daemon) localBindingMembership(ctx context.Context, binding localstore.Binding) (membership, error) {
	if d.Store == nil || d.HTTP == nil || binding.Origin != d.HTTP.Origin() || binding.Mode != "cooperative" {
		return membership{}, host.ErrBinding
	}
	value, err := d.coop(ctx, sessionCommand{Op: "cooperative_status", Space: binding.Space, Session: binding.Session,
		Registration: binding.Registration, Epoch: strconv.FormatInt(binding.Epoch, 10)})
	if err != nil {
		return membership{}, err
	}
	return value.(membership), nil
}

func (d *Daemon) attachLocalSession(ctx context.Context, home, space string, candidate agentadapter.Candidate) (membership, error) {
	path, lock, err := localstore.LockBinding(home, d.ID, candidate.ID, true)
	if err != nil {
		return membership{}, err
	}
	defer lock.Close()
	var binding localstore.Binding
	err = privatefs.ReadJSON(path, &binding)
	if err != nil && !os.IsNotExist(err) {
		return membership{}, err
	}
	if binding.Session != "" && (binding.Session != candidate.ID || binding.Mode != "cooperative" ||
		binding.Origin != d.HTTP.Origin() || agentadapter.Tool(binding.Tool) != candidate.Tool) {
		return membership{}, host.ErrBinding
	}
	if binding.State == "attached" || binding.State == "detaching" {
		member, err := d.localBindingMembership(ctx, binding)
		if err != nil {
			return membership{}, err
		}
		switch {
		case member.State == "attached" && member.Space == space && binding.CWD == candidate.CWD:
			if candidate.Title == "" {
				return member, nil
			}
		case member.State == "detached":
			binding.State = "detached"
		default:
			return membership{}, host.ErrBusy
		}
	}
	if binding.Session == "" || binding.State == "detached" {
		binding = localstore.Binding{Session: candidate.ID, Space: space, Origin: d.HTTP.Origin(), CWD: candidate.CWD,
			Name: candidate.Name, Mode: "cooperative", State: "pending_attach", Tool: candidate.Tool,
			Registration: identity.ID() + identity.ID(), Request: identity.ID()}
		if err := privatefs.WriteJSON(path, binding); err != nil {
			return membership{}, err
		}
	}
	if (binding.State != "pending_attach" && binding.State != "attached") ||
		binding.Space != space || binding.CWD != candidate.CWD {
		return membership{}, host.ErrBusy
	}
	request := binding.Request
	if candidate.Title != "" {
		// Titles can change repeatedly. The stable registration still deduplicates the membership.
		request = identity.ID()
	}
	value, err := d.coop(ctx, sessionCommand{Op: "attach_cooperative", Session: binding.Session, Space: space,
		CWD: binding.CWD, Name: binding.Name, Tool: binding.Tool, Registration: binding.Registration,
		Request: request, discovered: true, sessionName: candidate.Title})
	if err != nil {
		return membership{}, err
	}
	member := value.(membership)
	// Pull-only tools receive onboarding through their first inbox read.
	if binding.Worker != member.ID || binding.Epoch != member.Epoch {
		binding.GuidancePending = candidate.Tool != "codex"
	}
	binding.Worker, binding.Epoch, binding.State = member.ID, member.Epoch, member.State
	return member, privatefs.WriteJSON(path, binding)
}
