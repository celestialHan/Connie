package managed

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"connie/internal/daemon/runtime"
)

func newHost(ctx context.Context, cfg Config) *host {
	create := func(role, home string) *host {
		r := newRoleHost(ctx, home, cfg.RouterWork, role, cfg.Mock)
		r.serverOrigin, r.agentSocket = cfg.ServerOrigin, cfg.AgentSocket
		return r
	}
	r := create("router", cfg.RouterHome)
	if !cfg.Mock && cfg.WorkerHome != "" {
		r.worker = create("worker", cfg.WorkerHome)
		r.workspace = cfg.Workspace
		r.publishProfiles(nil, nil)
	}
	return r
}

func newRoleHost(ctx context.Context, home, cwd, role string, mock bool) *host {
	r := &host{role: role, ctx: ctx, mode: "real", home: home, cwd: cwd, binding: make(map[string]*binding)}
	if mock {
		r.mode = "mock"
		r.caps = Capabilities{State: "ready", Backend: "mock", Resume: true}
		return r
	}
	snapshot := r.probeProfile(ctx, nil)
	r.environment, r.caps = snapshot.environment, snapshot.caps
	return r
}

var serverName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func safeHome(home string) bool {
	_, err := runtime.Local().InspectProfileDirectory(home)
	return err == nil && checkedHome(home, "")
}

func (r *host) safeProfile() bool {
	policy, err := loadPolicy(filepath.Dir(r.home))
	if err != nil {
		return false
	}
	if !policy.role(r.role).Auth {
		return safeHome(r.home)
	}
	source, err := runtime.Local().InspectProfileDirectory(r.home)
	if err != nil {
		return false
	}
	link, err := os.Readlink(filepath.Join(r.home, "auth.json"))
	if err != nil || link == "" || link != personalAuth(source) {
		return false
	}
	return checkedHome(r.home, link)
}

func checkedHome(home, auth string) bool {
	for _, name := range []string{"sessions", "archived_sessions"} {
		info, err := os.Lstat(filepath.Join(home, name))
		if !os.IsNotExist(err) && (err != nil || !info.IsDir()) {
			return false
		}
	}
	for _, name := range []string{"auth.json", "config.toml", ".codex"} {
		if name == "auth.json" && auth != "" {
			continue
		}
		info, err := os.Lstat(filepath.Join(home, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || name == ".codex" || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return false
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 || stat.Uid != uint32(os.Getuid()) {
			return false
		}
	}
	return true
}

func (r *host) currentEnvironment() *runtime.Environment {
	r.capsMu.RLock()
	defer r.capsMu.RUnlock()
	return r.environment
}

func (r *host) requestsApproval(writable bool) bool {
	return writable && (r.role == "router" || r.workerApprovalAvailable())
}

func (r *host) approvalPolicy(workspaceWrite bool) string {
	if r.Probe().Backend == "app-server" && r.requestsApproval(workspaceWrite) {
		return "on-request"
	}
	return "never"
}

func (r *host) launchPolicy(cwd string, writable bool, in profileInputs) runtime.LaunchPolicy {
	return runtime.LaunchPolicy{
		CWD: cwd, WorkspaceWrite: writable, RequestApproval: r.requestsApproval(writable),
		DisableSkills: r.role == "worker" && len(in.skills) == 0, Servers: in.servers, SharedLogin: in.auth != "",
	}
}

func (r *host) open(ctx context.Context, cwd string, writable bool, in profileInputs, env []string, onCommand func(ctx context.Context, command json.RawMessage) map[string]string, events runtime.Notifications) (*runtime.Session, error) {
	if r.role == "router" && r.serverOrigin != "" {
		env = append([]string{"CONNIE_SERVER=" + r.serverOrigin}, env...)
	}
	return runtime.Local().OpenSession(r.ctx, ctx, runtime.Config{
		Environment: r.currentEnvironment(), LaunchPolicy: r.launchPolicy(cwd, writable, in),
		Env: env, OnCommand: onCommand, Events: events,
	})
}

func (r *host) missingLogin() *host {
	for _, host := range []*host{r, r.worker} {
		if host != nil {
			if caps := host.Probe(); !caps.Resume && caps.Reason == runtime.LoginRequired {
				return host
			}
		}
	}
	return nil
}

func (profiles codexProfiles) LoginStatus() (string, bool) {
	r := profiles.host
	if target := r.missingLogin(); target != nil {
		if !r.loginMu.TryLock() {
			return target.role, true
		}
		r.loginMu.Unlock()
		return target.role, false
	}
	return "", false
}

// Use Codex's own system-browser flow. Never relay auth URLs or tokens to a
// Workbench caller. Only activate the role after all native probes pass again.
func (profiles codexProfiles) LoginMissing(changed func()) {
	r := profiles.host
	if !r.loginMu.TryLock() {
		return
	}
	go func() {
		defer r.loginMu.Unlock()
		for target := r.missingLogin(); target != nil; target = r.missingLogin() {
			fresh := target.loginAndProbe()
			if fresh == nil {
				return
			}
			if target == r {
				r.publishProfiles(fresh, nil)
			} else {
				r.publishProfiles(nil, fresh)
			}
			if !fresh.caps.Resume {
				return
			}
			changed()
		}
	}()
}

func (r *host) loginAndProbe() *profileSnapshot {
	ctx, cancel := context.WithTimeout(r.ctx, 4*time.Minute)
	defer cancel()
	env := r.currentEnvironment()
	if env == nil {
		return nil
	}
	rt := runtime.Local()
	if state := rt.GetLoginState(ctx, env); !state.Authenticated && !state.APIKeyConfigured {
		if rt.LoginProfile(ctx, env) != nil {
			return nil
		}
	}
	fresh := r.probeProfile(ctx, env)
	if ctx.Err() != nil || fresh.environment == nil {
		return nil
	}
	return fresh
}
