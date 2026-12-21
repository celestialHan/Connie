package managed

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"connie/internal/daemon/runtime"
	"connie/internal/infra/privatefs"
)

func (r *host) recordRecovery(space string, success bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.recovery == nil {
		r.recovery = make(map[string]bool)
	}
	r.recovery[space] = !success
}

func (r *host) recoveryStatus(space string) string {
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

// Keep the probe result separate until both roles are ready to publish.
type profileSnapshot struct {
	environment *runtime.Environment
	caps        Capabilities
}

func (r *host) probeProfile(ctx context.Context, pin *runtime.Environment) *profileSnapshot {
	r.profileMu.Lock()
	defer r.profileMu.Unlock()
	env, caps := runtime.Local().ProbeEnvironment(ctx, runtime.ProbeConfig{
		Home: r.home, Pin: pin, CheckHome: r.safeProfile,
		PrepareProfile: func() (runtime.LaunchPolicy, error) {
			in, err := r.prepareProfile()
			return r.launchPolicy(r.cwd, r.role == "router", in), err
		},
	})
	return &profileSnapshot{environment: env, caps: caps}
}

func (r *host) refreshProfiles(force bool, changed func()) {
	before := r.Probe()
	probe := func(target *host) *profileSnapshot {
		if target == nil || r.ctx.Err() != nil {
			return nil
		}
		caps := target.Probe()
		if !force && caps.Resume && runtime.Local().GetLoginState(r.ctx, target.currentEnvironment()) == caps.LoginState {
			return nil
		}
		return target.probeProfile(r.ctx, nil)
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

func (profiles codexProfiles) Refresh(changed func()) {
	r := profiles.host
	if r.mode != "real" || !r.loginMu.TryLock() {
		return
	}
	defer r.loginMu.Unlock()
	r.refreshProfiles(false, changed)
}

func (r *host) profileStatus(space string) map[string]any {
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

func (p codexPolicy) revision() string {
	body, _ := json.Marshal(p)
	return profileHash(body)
}

func (profiles codexProfiles) Settings(space string) (map[string]any, error) {
	r := profiles.host
	if r.worker == nil {
		return nil, ErrUnavailable
	}
	base := filepath.Dir(r.home)
	p, err := loadPolicy(base)
	if err != nil {
		return nil, err
	}
	source, err := runtime.Local().InspectProfileDirectory(r.home)
	if err != nil {
		return nil, err
	}
	cfg, err := userSettings(source)
	servers := map[string]bool{}
	for _, role := range []string{"router", "worker"} {
		overlay, _ := readSettings(filepath.Join(base, "config", role+"-mcp.toml"))
		for name := range mergeServers(cfg, overlay, profileSelection{Mode: "all"}) {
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

func (profiles codexProfiles) Update(raw []byte, revision string, changed func()) error {
	r := profiles.host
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
func (r *host) savePolicy(raw []byte, revision string) error {
	p, err := parsePolicy(raw)
	if err != nil {
		return err
	}
	base := filepath.Dir(r.home)
	old, err := loadPolicy(base)
	if err != nil {
		return err
	}
	if revision != old.revision() {
		return ErrStalePolicy
	}
	for _, target := range []*host{r, r.worker} {
		profile := p.role(target.role)
		if profile.Auth && !old.role(target.role).Auth {
			if _, err := os.Lstat(filepath.Join(target.home, "auth.json")); !os.IsNotExist(err) {
				return ErrBinding
			}
		}
		source, err := runtime.Local().InspectProfileDirectory(target.home)
		if err != nil {
			return err
		}
		in, err := target.profileInputs(profile, source)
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

type codexProfiles struct{ host *host }

func (r *host) Profiles() Profiles { return codexProfiles{r} }

// WatchAgents refreshes only providers with managed profiles. Existing sessions
// stay bound to the host that created them.
func (r *host) WatchAgents(ctx context.Context, changed func()) {
	if r.mode != "real" {
		return
	}
	tick := time.NewTicker(2 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			refreshAgents(ctx, []Profiles{r.Profiles()}, changed)
		}
	}
}

func refreshAgents(ctx context.Context, all []Profiles, changed func()) {
	for _, p := range all {
		if ctx.Err() != nil {
			return
		}
		if p != nil {
			p.Refresh(changed)
		}
	}
}
