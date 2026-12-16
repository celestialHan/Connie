package host

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"connie/internal/pkg/privatefs"
)

func validServers(actual map[string]json.RawMessage, expected map[string]any, write bool) bool {
	if write && len(actual) != len(expected) {
		return false
	}
	for name, raw := range actual {
		if _, ok := expected[name]; !ok {
			return false
		}
		var state struct {
			Enabled *bool `json:"enabled"`
		}
		if json.Unmarshal(raw, &state) != nil || (state.Enabled == nil || *state.Enabled) != write {
			return false
		}
	}
	return true
}

func (r *Runtime) recordRecovery(space string, success bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.recovery == nil {
		r.recovery = make(map[string]bool)
	}
	r.recovery[space] = !success
}

func (r *Runtime) recoveryStatus(space string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if failed, known := r.recovery[space]; known {
		if failed {
			return "failed"
		}
		return "restored"
	}
	return "unverified"
}

// Probe in a disposable runtime. Never replace running sessions or lose their
// approval bindings when the CLI is installed or a profile is signed in.
func (r *Runtime) probeProfile(ctx context.Context, pinned bool) *Runtime {
	r.profileMu.Lock()
	defer r.profileMu.Unlock()
	fresh := newRuntime(ctx, r.home, r.cwd, r.Probe().Backend, r.role, false)
	defer fresh.Close()
	if ctx.Err() != nil {
		return nil
	}
	r.capsMu.RLock()
	defer r.capsMu.RUnlock()
	if pinned && (fresh.binaryInfo == nil || r.binaryInfo == nil || !os.SameFile(fresh.binaryInfo, r.binaryInfo) || fresh.caps.Version != r.caps.Version) {
		return nil
	}
	return fresh
}

func (r *Runtime) refreshProfiles(force bool, changed func()) {
	before := r.Probe()
	probe := func(target *Runtime) *Runtime {
		if target == nil || r.ctx.Err() != nil {
			return nil
		}
		caps := target.Probe()
		if !force && caps.Resume {
			loggedIn, key := target.loginState()
			if loggedIn == caps.Authenticated && key == caps.APIKeyConfigured {
				return nil
			}
		}

		return target.probeProfile(r.ctx, false)
	}
	router, worker := probe(r), probe(r.worker)
	if r.ctx.Err() != nil {
		return
	}
	r.publishProfiles(router, worker)
	if before != r.Probe() {
		changed()
	}
}

func (r *Runtime) RefreshProfiles(changed func()) {
	if r.mode != "real" || !r.loginMu.TryLock() {
		return
	}
	defer r.loginMu.Unlock()
	r.refreshProfiles(false, changed)
}

func (r *Runtime) profileStatus(space string) map[string]any {
	c := r.Probe()
	_, err := os.Lstat(filepath.Join(r.home, "auth.json"))
	reason := c.Reason
	if c.Resume {
		reason = ""
	}
	return map[string]any{"version": c.Version, "cli": c.CLI, "authenticated": c.Authenticated, "api_key_configured": c.APIKeyConfigured, "ready": c.Resume, "reason": reason,
		"recovery": r.recoveryStatus(space), "has_auth": !os.IsNotExist(err)}
}

var ErrStalePolicy = errors.New("codex policy changed")

func (p CodexPolicy) revision() string {
	body, _ := json.Marshal(p)
	return profileHash(body)
}

func (r *Runtime) CodexSettings(space string) (map[string]any, error) {
	if r.worker == nil {
		return nil, ErrUnavailable
	}
	base := filepath.Dir(r.home)
	p, err := LoadPolicy(base)
	if err != nil {
		return nil, err
	}
	source := personalHome()
	cfg, err := userSettings(source)
	servers := map[string]bool{}
	for _, role := range []string{"router", "worker"} {
		overlay, _ := readSettings(filepath.Join(base, "config", role+"-mcp.toml"))
		for name := range mergeServers(cfg, overlay, Selection{Mode: "all"}) {
			servers[name] = true
		}
	}
	busy := !r.loginMu.TryLock()
	if !busy {
		r.loginMu.Unlock()
	}
	return map[string]any{
		"policy": p, "revision": p.revision(), "busy": busy, "router": r.profileStatus(space), "worker": r.worker.profileStatus(space),
		"auth_available": personalAuth(source) != "", "preferences_available": err == nil,
		"skills": slices.Sorted(maps.Keys(personalSkills(source))), "servers": slices.Sorted(maps.Keys(servers)),
	}, nil
}

func (r *Runtime) UpdateProfiles(raw []byte, revision string, changed func()) error {
	if r.worker == nil || !r.loginMu.TryLock() {
		return ErrBusy
	}
	if raw != nil {
		if err := r.savePolicy(raw, revision); err != nil {
			r.loginMu.Unlock()
			return err
		}
	}
	go func() {
		defer r.loginMu.Unlock()
		r.refreshProfiles(true, changed)
	}()
	return nil
}

// loginMu serializes the revision check and write across all workbench sessions.
func (r *Runtime) savePolicy(raw []byte, revision string) error {
	p, err := parsePolicy(raw)
	if err != nil {
		return err
	}
	base := filepath.Dir(r.home)
	old, err := LoadPolicy(base)
	if err != nil {
		return err
	}
	if revision != old.revision() {
		return ErrStalePolicy
	}
	for _, target := range []*Runtime{r, r.worker} {
		profile := p.role(target.role)
		if profile.Auth && !old.role(target.role).Auth {
			if _, err := os.Lstat(filepath.Join(target.home, "auth.json")); !os.IsNotExist(err) {
				return ErrBinding
			}
		}
		in, err := target.profileInputs(profile, personalHome())
		if err != nil {
			return err
		}
		if len(in.config) > 0 {
			path := filepath.Join(target.home, "config.toml")
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				var existing managedProfile
				data, err := readSource(path)
				if err != nil || privatefs.ReadJSON(filepath.Join(target.home, ".connie-profile.json"), &existing) != nil || !existing.ownsConfig(data) {
					return ErrBinding
				}
			}
		}
	}
	return privatefs.WriteJSON(filepath.Join(base, "config", "codex.json"), p)
}
