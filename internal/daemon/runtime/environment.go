package runtime

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"connie/internal/daemon/runtime/adapter"
	"connie/internal/infra/privatefs"
)

// ProbeConfig describes an isolated profile. A login recheck must match Pin.
type ProbeConfig struct {
	Home           string
	Pin            *Environment
	PrepareProfile func() (LaunchPolicy, error)
	CheckHome      func() bool
}

// LaunchPolicy is shared by the disposable probe and regular sessions.
type LaunchPolicy struct {
	CWD             string
	WorkspaceWrite  bool
	RequestApproval bool
	DisableSkills   bool
	Servers         map[string]any
	SharedLogin     bool
}

// LoginState reports local evidence only. A configured key may still be invalid.
type LoginState struct {
	APIKeyConfigured bool `json:"api_key_configured,omitempty"`
	Authenticated    bool `json:"authenticated"`
}

type Capabilities struct {
	LoginState
	CLI             bool   `json:"cli_available"`
	State           string `json:"state"`
	Reason          string `json:"reason,omitempty"`
	Backend         string `json:"backend"`
	Version         string `json:"version,omitempty"`
	Resume          bool   `json:"resume"`
	BackgroundSpawn bool   `json:"background_spawn"`
	BindExisting    bool   `json:"bind_existing"`
	InputBusy       bool   `json:"input_busy"`
	Visible         bool   `json:"visible_spawn"`
	Exclusive       bool   `json:"exclusive_turn"`
	Steer           bool   `json:"steer_supported"`
}

const LoginRequired = "isolated_home_not_logged_in"

var versionPattern = regexp.MustCompile(`(?i)^(?:codex(?:-cli)?[ /])?v?((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[a-z0-9-]+(?:\.[a-z0-9-]+)*)?(?:\+[a-z0-9-]+(?:\.[a-z0-9-]+)*)?)$`)

// Environment pins one executable and profile. Only the runtime can mark it
// ready to open sessions, after an ephemeral thread passed the sandbox checks.
type Environment struct {
	home, binary, version, pathPrefix string
	binaryInfo                        os.FileInfo
	checkHome                         func() bool
	verified, loginAllowed            bool
}

// GetEnvironmentVariables forwards only configured executable and profile
// locations to the daemon. Session IDs and credentials belong to the caller.
func (service) GetEnvironmentVariables() []string {
	env := make([]string, 0, len(providers)+1)
	inherit := func(key string) {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	for _, p := range providers {
		if profile, ok := p.provider.(profileProvider); ok {
			inherit(profile.BinaryEnv())
		}
		inherit(p.HomeEnv())
	}
	return env
}

// InspectProfileDirectory also runs before settings changes and before every launch.
// Always reevaluate links, even when a previous probe resolved the same home.
func (service) InspectProfileDirectory(home string) (string, error) {
	if privatefs.CheckDirectory(home) != nil {
		return "", ErrBinding
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return "", ErrBinding
	}
	defaultHome := adapter.CodexHome(user, "")
	canonical, err := filepath.EvalSymlinks(defaultHome)
	if err != nil && !os.IsNotExist(err) {
		return "", ErrBinding
	}
	var source string
	configured := os.Getenv(codex{}.HomeEnv())
	if configured == "" || filepath.IsAbs(configured) {
		if path, err := filepath.EvalSymlinks(adapter.CodexHome(user, configured)); err == nil && filepath.IsAbs(path) {
			source = path
		}
	}
	for _, root := range []string{defaultHome, canonical, source} {
		if root != "" && (home == root || strings.HasPrefix(home, root+string(os.PathSeparator))) {
			return "", ErrBinding
		}
	}
	return source, nil
}

func (p *Environment) command(ctx context.Context, cwd string, args ...string) (*exec.Cmd, error) {
	if p == nil || p.checkHome == nil || !p.checkHome() {
		return nil, ErrUnavailable
	}
	info, err := os.Stat(p.binary)
	if err != nil || !p.matchesBinary(info) {
		return nil, ErrUnavailable
	}
	cmd := exec.CommandContext(ctx, p.binary, args...)
	cmd.Dir = cwd
	cmd.WaitDelay = time.Second
	for _, key := range []string{"HOME", "CODEX_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		cmd.Env = append(cmd.Env, key+"="+p.home)
	}
	for _, key := range []string{"LANG", "LC_ALL", "LC_CTYPE", "TERM"} {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	path, hasPath := os.LookupEnv("PATH")
	if p.pathPrefix != "" {
		first, _, _ := strings.Cut(path, string(os.PathListSeparator))
		if first != p.pathPrefix {
			if path != "" {
				path = string(os.PathListSeparator) + path
			}
			path, hasPath = p.pathPrefix+path, true
		}
	}
	if hasPath {
		cmd.Env = append(cmd.Env, "PATH="+path)
	}
	return cmd, nil
}

type cappedOutput struct{ bytes.Buffer }

func (w *cappedOutput) Write(p []byte) (int, error) {
	if len(p) > 128*1024-w.Len() {
		return 0, errors.New("Codex probe output too large")
	}
	return w.Buffer.Write(p)
}

func (p *Environment) probeCommand(parent context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	cmd, err := p.command(ctx, p.home, args...)
	if err != nil {
		return "", err
	}
	var out cappedOutput
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	return out.String(), err
}

// ProbeEnvironment retains the CLI diagnosis even when profile setup fails.
// Login can continue on an unverified environment, but execution cannot.
func (rt service) ProbeEnvironment(ctx context.Context, cfg ProbeConfig) (*Environment, Capabilities) {
	caps := Capabilities{State: "degraded", Backend: "app-server"}
	p := &Environment{home: cfg.Home, checkHome: cfg.CheckHome, binary: adapter.ResolveCodex(ctx)}
	if info, err := os.Stat(p.binary); err == nil && info.Mode().IsRegular() {
		p.binaryInfo = info
		caps.CLI = true
	}
	if cfg.Pin != nil && (cfg.Pin.home != p.home || !cfg.Pin.matchesBinary(p.binaryInfo)) {
		caps.Reason = "version_unknown"
		return nil, caps
	}
	policy, reason := rt.prepareEnvironment(cfg, p)
	if reason != "" {
		caps.Reason = reason
		return nil, caps
	}
	caps.Version, caps.Reason = p.checkVersion(ctx)
	if cfg.Pin != nil && cfg.Pin.version != caps.Version {
		caps.Reason = "version_unknown"
		return nil, caps
	}
	if caps.Reason != "" {
		return nil, caps
	}
	p.version = caps.Version
	caps.LoginState = rt.GetLoginState(ctx, p)
	if !caps.Authenticated && !caps.APIKeyConfigured {
		if policy.SharedLogin {
			caps.Reason = "shared_login_unavailable"
			return nil, caps
		}
		caps.Reason = LoginRequired
		p.loginAllowed = true
		return p, caps
	}
	caps.Reason = rt.verifyLaunch(ctx, p, policy)
	if caps.Reason != "" {
		// Publish the actual launch failure after login without enabling execution.
		return p, caps
	}
	p.verified = true
	caps.State, caps.Resume = "detected", true
	return p, caps
}

func (rt service) prepareEnvironment(cfg ProbeConfig, p *Environment) (LaunchPolicy, string) {
	if _, err := rt.InspectProfileDirectory(cfg.Home); err != nil || cfg.CheckHome == nil {
		return LaunchPolicy{}, "unsafe_codex_home"
	}
	if cfg.PrepareProfile == nil {
		return LaunchPolicy{}, "codex_profile_invalid"
	}
	policy, err := cfg.PrepareProfile()
	if err != nil {
		if errors.Is(err, ErrUnavailable) {
			return LaunchPolicy{}, "shared_login_unavailable"
		}
		return LaunchPolicy{}, "codex_profile_invalid"
	}
	if p.binaryInfo == nil {
		return LaunchPolicy{}, "codex_missing"
	}
	if !p.checkHome() {
		return LaunchPolicy{}, "unsafe_codex_home"
	}
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			p.pathPrefix = filepath.Dir(resolved)
		}
	}
	return policy, ""
}

func (p *Environment) matchesBinary(info os.FileInfo) bool {
	return p.binaryInfo != nil && info != nil && os.SameFile(p.binaryInfo, info) &&
		p.binaryInfo.Size() == info.Size() && p.binaryInfo.ModTime() == info.ModTime()
}

func (p *Environment) checkVersion(ctx context.Context) (string, string) {
	output, err := p.probeCommand(ctx, "--version")
	version := versionPattern.FindStringSubmatch(strings.TrimSpace(output))
	if err != nil || len(version) == 0 {
		return "", "version_unknown"
	}
	minor, _ := strconv.ParseUint(version[3], 10, 53)
	if version[2] == "0" && (minor < 165 || minor == 165 && version[4] == "0" && version[5] != "") {
		return version[1], "version_below_minimum"
	}
	return version[1], ""
}

func (rt service) verifyLaunch(ctx context.Context, p *Environment, policy LaunchPolicy) string {
	output, err := p.probeCommand(ctx, "app-server", "--help")
	if err != nil || !strings.Contains(output, "--listen") {
		return "app_server_unavailable"
	}

	handshake, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	connection, err := openSession(handshake, handshake, Config{Environment: p, LaunchPolicy: policy})
	if err != nil {
		return "native_policy_unverified"
	}
	defer rt.CloseSession(connection)
	if _, err = connection.startThread(handshake, "", true); err != nil {
		return "native_thread_unverified"
	}
	return ""
}

func (service) LoginProfile(ctx context.Context, p *Environment) error {
	if p == nil || !p.loginAllowed {
		return ErrUnavailable
	}
	cmd, err := p.command(ctx, p.home, "login")
	if err != nil {
		return err
	}
	return cmd.Run()
}

func (service) GetLoginState(ctx context.Context, p *Environment) LoginState {
	if p == nil {
		return LoginState{}
	}
	output, err := p.probeCommand(ctx, "login", "status")
	if err != nil {
		return LoginState{}
	}
	return parseLoginStatus(output)
}

// Codex defers API key validation until a request is made. Avoid treating a
// configured key as a successful identity check or retaining the key hint.
func parseLoginStatus(output string) LoginState {
	text := strings.ToLower(strings.TrimSpace(output))
	if strings.Contains(text, "not logged in") {
		return LoginState{}
	}
	if strings.HasPrefix(text, "api key configured") || strings.HasPrefix(text, "logged in using an api key") {
		return LoginState{APIKeyConfigured: true}
	}
	return LoginState{Authenticated: strings.HasPrefix(text, "logged in")}
}
