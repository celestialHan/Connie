// Package host owns the boundary between Connie claims and native Codex evidence.
package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"connie/internal/local/agentadapter"
	"connie/internal/local/identity"
	"connie/internal/pkg/privatefs"
)

var ErrUnavailable = errors.New("host capability unavailable")
var ErrBinding = errors.New("host binding mismatch")

type Capabilities struct {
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

type Spec struct {
	Credential string          `json:"-"`
	Space      string          `json:"space_id,omitempty"`
	Scope      json.RawMessage `json:"scope,omitempty"`
	Claim      string          `json:"claim_id"`
	Session    string          `json:"session_id"`
	Task       string          `json:"task_id,omitempty"`
	Work       string          `json:"work_id,omitempty"`
	Launch     string          `json:"launch_id,omitempty"`
	CWD        string          `json:"cwd,omitempty"`
	Text       string          `json:"-"`

	ReplyMessageID string `json:"-"`
	InboxItem      string `json:"-"`
	InboxOffset    int    `json:"-"`
	ApprovalReview string `json:"-"`
	Worker         string `json:"-"`
	MemberEpoch    int64  `json:"-"`
	ApprovedSpawn  bool   `json:"-"`
}

type Evidence struct {
	Summary     string `json:"summary,omitempty"`
	SessionName string `json:"-"`
	Spec
	Thread       string `json:"thread_id,omitempty"`
	Turn         string `json:"turn_id,omitempty"`
	Source       string `json:"source"`
	State        string `json:"state"`
	Verified     bool   `json:"verified"`
	Owned        bool   `json:"owned"`
	Visible      bool   `json:"visible,omitempty"`
	Intervenable bool   `json:"intervenable,omitempty"`
}

type Image struct {
	MediaType string
	Bytes     []byte
}

type Host interface {
	Probe() Capabilities
	StartRouter(ctx context.Context, spec Spec) (Evidence, error)
	Launch(ctx context.Context, spec Spec) (Evidence, error)
	Inspect(ctx context.Context, claim string) (Evidence, error)
	Reserve(ctx context.Context, spec Spec) error
	Start(ctx context.Context, spec Spec) (Evidence, error)
	Input(ctx context.Context, spec Spec, text string, images ...Image) (Evidence, error)
	Steer(ctx context.Context, spec Spec, text string) (Evidence, error)
	Interrupt(ctx context.Context, spec Spec, expectedTurn string) error
	Reconcile(ctx context.Context, spec Spec) (Evidence, error)
	Refresh(ctx context.Context, spec Spec, token string) error
	Close()
}

type Runtime struct {
	role, serverOrigin, exeDir string
	routerReplies              RouterReplyRecorder
	pendingRouterReplies       []pendingRouterReply
	workerApprovalRequest      WorkerApprovalRequest
	routerSocket               string

	bootstrap         func(ctx context.Context, session, goal string) error
	workspace         string
	worker            *Runtime
	tools             ToolHandler
	store             Facts
	ctx               context.Context
	mode              string
	caps              Capabilities
	home, cwd, binary string
	binaryInfo        os.FileInfo
	mu                sync.Mutex
	closed            bool
	binding           map[string]*binding
}

type binding struct {
	imageDir                     string
	replyMessageID, replyItemID  string
	replyBuf                     strings.Builder
	replyCapped, replyCommentary bool
	workerFinal, workerFinalTurn string
	inboxItem                    string
	inboxOffset                  int

	commandApproval   *pendingCommandApproval
	sessionApprovalID string
	routerSessionKey  string
	approvalReview    string
	reviewDecision    string
	reviewTurn        string

	closed        bool
	retired       bool
	interrupting  bool
	deadline      *time.Timer
	attachProof   string
	workspace     string
	terminal      *terminalSession
	reserved      string
	delegate      bool
	active        bool
	startingTurn  bool
	terminalTurn  string
	terminalState string
	summary       string
	proof         Evidence
	rpc           agentadapter.Session
	token         string
}

func New(ctx context.Context, home, cwd, backend string, mock bool) *Runtime {
	return newRuntime(ctx, home, cwd, backend, "router", mock)
}

func newRuntime(ctx context.Context, home, cwd, backend, role string, mock bool) *Runtime {
	r := &Runtime{role: role, ctx: ctx, mode: "real", home: home, cwd: cwd, binding: make(map[string]*binding)}
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			r.exeDir = filepath.Dir(resolved)
		}
	}
	if mock {
		r.mode = "mock"
		r.caps = Capabilities{State: "ready", Backend: "mock", Resume: true}
		return r
	}
	r.caps = Capabilities{State: "degraded", Backend: backend, Reason: "codex_missing"}
	name := os.Getenv("CONNIE_CODEX_BIN")
	if name == "" {
		name = "codex"
	}
	if name != "codex" && !filepath.IsAbs(name) {
		return r
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return r
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return r
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return r
	}
	r.binary, r.binaryInfo = path, info
	if !safeHome(home) {
		r.caps.Reason = "unsafe_codex_home"
		return r
	}
	output, err := r.probeCommand("--version")
	version := versionPattern.FindStringSubmatch(strings.TrimSpace(output))
	if err != nil || len(version) == 0 {
		r.caps.Reason = "version_unknown"
		return r
	}
	r.caps.Version = version[1]
	minor, _ := strconv.ParseUint(version[3], 10, 53)
	if version[2] == "0" && (minor < 165 || minor == 165 && version[4] == "0" && version[5] != "") {
		r.caps.Reason = "version_below_minimum"
		return r
	}
	output, err = r.probeCommand("login", "status")
	if err != nil || !strings.Contains(strings.ToLower(output), "logged in") || strings.Contains(strings.ToLower(output), "not logged in") {
		r.caps.Reason = "isolated_home_not_logged_in"
		return r
	}
	if backend == "exec" {
		if !r.execCapable() {
			r.caps.Reason = "exec_policy_unverified"
			return r
		}
		r.caps.State, r.caps.Reason, r.caps.Resume = "detected", "", true
		return r
	}
	if backend != "app-server" {
		r.caps.Reason = "backend_unavailable"
		return r
	}
	output, err = r.probeCommand("app-server", "--help")
	if err != nil || !strings.Contains(output, "--listen") {
		r.caps.Reason = "app_server_unavailable"
		return r
	}
	handshake, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	workspaceWrite := r.role == "router"
	rpc, err := r.open(handshake, cwd, workspaceWrite, nil, nil, agentadapter.Notifications{})
	if err != nil {
		r.caps.Reason = "native_policy_unverified"
		return r
	}
	_, err = r.newNativeThread(handshake, rpc, cwd, workspaceWrite, map[string]any{"ephemeral": true, "dynamicTools": []any{}})
	rpc.Close()
	if err != nil {
		r.caps.Reason = "native_thread_unverified"
		return r
	}
	r.caps.State, r.caps.Reason, r.caps.Resume = "detected", "", true
	return r
}

var versionPattern = regexp.MustCompile(`(?i)^(?:codex(?:-cli)?[ /])?v?((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[a-z0-9-]+(?:\.[a-z0-9-]+)*)?(?:\+[a-z0-9-]+(?:\.[a-z0-9-]+)*)?)$`)

func safeHome(home string) bool {
	if privatefs.CheckDirectory(home) != nil {
		return false
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	defaultHome := filepath.Join(user, ".codex")
	canonical, err := filepath.EvalSymlinks(defaultHome)
	if err != nil && !os.IsNotExist(err) {
		return false
	}
	for _, root := range []string{defaultHome, canonical} {
		if root != "" && (home == root || strings.HasPrefix(home, root+string(os.PathSeparator))) {
			return false
		}
	}
	for _, name := range []string{"auth.json", "config.toml", ".codex"} {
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

func (r *Runtime) command(ctx context.Context, cwd string, args ...string) (*exec.Cmd, error) {
	if !safeHome(r.home) {
		return nil, ErrUnavailable
	}
	info, err := os.Stat(r.binary)
	if err != nil || !os.SameFile(info, r.binaryInfo) || info.Size() != r.binaryInfo.Size() || info.ModTime() != r.binaryInfo.ModTime() {
		return nil, ErrUnavailable
	}
	cmd := exec.CommandContext(ctx, r.binary, args...)
	cmd.Dir = cwd
	cmd.WaitDelay = time.Second
	for _, key := range []string{"HOME", "CODEX_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		cmd.Env = append(cmd.Env, key+"="+r.home)
	}
	for _, key := range []string{"LANG", "LC_ALL", "LC_CTYPE", "TERM"} {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	path, hasPath := os.LookupEnv("PATH")
	if r.role == "router" && r.caps.Backend == "app-server" {
		first, _, _ := strings.Cut(path, string(os.PathListSeparator))
		if r.exeDir != "" && first != r.exeDir {
			if path != "" {
				path = string(os.PathListSeparator) + path
			}
			path, hasPath = r.exeDir+path, true
		}
		if r.serverOrigin != "" {
			cmd.Env = append(cmd.Env, "CONNIE_SERVER="+r.serverOrigin)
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

func (r *Runtime) probeCommand(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(r.ctx, 2*time.Second)
	defer cancel()
	cmd, err := r.command(ctx, r.home, args...)
	if err != nil {
		return "", err
	}
	var out cappedOutput
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	return out.String(), err
}

var readOnlyPolicy = []string{
	"-c", `approval_policy="never"`, "-c", `sandbox_mode="read-only"`,
	"-c", "features.shell_tool=false", "-c", "features.unified_exec=false", "-c", "features.hooks=false",
	"-c", "features.skills=false", "-c", `web_search="disabled"`, "-c", "mcp_servers={}",
	"-c", "features.apps=false", "-c", "features.remote_plugin=false", "-c", "features.tool_suggest=false",
}

var workspaceWritePolicy = []string{
	"-c", `sandbox_mode="workspace-write"`,
	"-c", "sandbox_workspace_write.writable_roots=[]", "-c", "sandbox_workspace_write.network_access=true",
	"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true",
	"-c", "features.shell_tool=true", "-c", "features.unified_exec=false", "-c", "features.hooks=false",
	"-c", `web_search="disabled"`, "-c", "mcp_servers={}",
	"-c", "features.apps=false", "-c", "features.remote_plugin=false", "-c", "features.tool_suggest=false",
}

func sandboxMode(workspaceWrite bool) string {
	if workspaceWrite {
		return "workspace-write"
	}
	return "read-only"
}

func (r *Runtime) ConfigureServerOrigin(origin string) { r.serverOrigin = origin }

func (r *Runtime) approvalPolicy(workspaceWrite bool) string {
	if workspaceWrite && r.caps.Backend == "app-server" && (r.role == "router" || r.workerApprovalAvailable()) {
		return "on-request"
	}
	return "never"
}

func (r *Runtime) open(ctx context.Context, cwd string, workspaceWrite bool, extraEnv []string, request agentadapter.Handler, events agentadapter.Notifications) (agentadapter.Session, error) {
	args := []string{"app-server", "--listen", "stdio://"}
	var shellHome string
	if workspaceWrite {
		var err error
		shellHome, err = os.UserHomeDir()
		if err != nil || !filepath.IsAbs(shellHome) {
			return nil, ErrUnavailable
		}
		quotedHome, _ := json.Marshal(shellHome)
		args = append(args, "-c", "approval_policy="+strconv.Quote(r.approvalPolicy(workspaceWrite)), "-c", `approvals_reviewer="user"`)
		args = append(args, workspaceWritePolicy...)
		args = append(args, "-c", "shell_environment_policy.set.HOME="+string(quotedHome))
		if r.role == "worker" {
			args = append(args, "-c", "features.skills=false")
		}
	} else {
		args = append(args, readOnlyPolicy...)
	}
	cmd, err := r.command(r.ctx, cwd, args...)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	rpc, err := agentadapter.StartCodex(r.ctx, cmd, request, events)
	if err != nil {
		return nil, err
	}
	verified := false
	defer func() {
		if !verified {
			rpc.Close()
		}
	}()
	init, err := rpc.Initialize(ctx)
	if err != nil {
		return nil, err
	}
	agent := strings.Fields(init.UserAgent)
	if len(agent) == 0 || init.CodexHome != r.home || agent[0] != "connie/"+r.caps.Version {
		return nil, ErrBinding
	}
	if err := rpc.Initialized(ctx); err != nil {
		return nil, err
	}
	applied, err := rpc.ReadConfig(ctx, cwd)
	if err != nil {
		return nil, err
	}
	if applied.Approval != r.approvalPolicy(workspaceWrite) || applied.Sandbox != sandboxMode(workspaceWrite) || applied.Search != "disabled" || len(applied.MCP) != 0 {
		return nil, ErrBinding
	}
	if applied.Approval == "on-request" && applied.Reviewer != "user" {
		return nil, ErrBinding
	}
	for _, name := range []string{"unified_exec", "hooks", "apps"} {
		if flag := applied.Features[name]; flag == nil || *flag {
			return nil, ErrBinding
		}
	}
	if flag := applied.Features["shell_tool"]; flag == nil || *flag != workspaceWrite {
		return nil, ErrBinding
	}
	if workspaceWrite && applied.ShellEnvironment.Set["HOME"] != shellHome {
		return nil, ErrBinding
	}
	verified = true
	return rpc, nil
}

func (r *Runtime) Probe() Capabilities { return r.caps }

func (r *Runtime) StartRouter(ctx context.Context, s Spec) (Evidence, error) {
	if !r.caps.Resume || s.Claim == "" {
		return Evidence{}, ErrUnavailable
	}
	if s.Session == "" {
		s.Session = identity.ID()
	}
	if s.CWD == "" {
		s.CWD = r.cwd
	}
	if r.mode == "real" && r.caps.Backend == "app-server" {
		if s.CWD != r.cwd || !nativeID.MatchString(s.Session) || privatefs.CheckDirectory(r.cwd) != nil {
			return Evidence{}, ErrBinding
		}
		s.CWD = filepath.Join(r.cwd, s.Session)
		if err := os.Mkdir(s.CWD, 0700); err != nil && !os.IsExist(err) {
			return Evidence{}, err
		}
		if err := privatefs.CheckDirectory(s.CWD); err != nil {
			return Evidence{}, err
		}
	}
	r.mu.Lock()
	if r.closed || r.binding[s.Claim] != nil {
		r.mu.Unlock()
		return Evidence{}, ErrBinding
	}
	b := &binding{proof: Evidence{Spec: s, State: "starting"}, token: s.Credential}
	b.proof.Credential = ""
	r.binding[s.Claim] = b
	r.mu.Unlock()
	if r.mode == "mock" {
		r.mu.Lock()
		b.proof.State, b.proof.Source, b.proof.Verified, b.proof.Owned = "running", "explicit_mock", true, true
		proof := b.proof
		r.mu.Unlock()
		return proof, nil
	}
	if r.caps.Backend == "exec" {
		return r.execTurn(ctx, b, "Read the Connie project name and coordinate the requested work.")
	}
	proof, err := r.openBinding(ctx, b, s.CWD, "router", nil)
	if err != nil {
		r.closeBinding(b)
	}
	return proof, err
}

// ResumeRouter rebinds an existing native thread in the Router workspace.
func (r *Runtime) ResumeRouter(ctx context.Context, s Spec, thread string) (Evidence, error) {
	if r.mode != "real" || r.role != "router" || r.caps.Backend != "app-server" || !r.caps.Resume {
		return Evidence{}, ErrUnavailable
	}
	if !nativeID.MatchString(s.Session) || s.Claim == "" || s.Space == "" || s.Credential == "" ||
		thread != "" && !nativeID.MatchString(thread) {
		return Evidence{}, ErrBinding
	}
	cwd := filepath.Join(r.cwd, s.Session)
	if privatefs.CheckDirectory(cwd) != nil || (s.CWD != "" && s.CWD != cwd) {
		return Evidence{}, ErrBinding
	}
	s.CWD = cwd
	b := &binding{proof: Evidence{Spec: s, State: "starting"}, token: s.Credential}
	b.proof.Credential = ""
	r.mu.Lock()
	if r.closed || r.binding[s.Claim] != nil {
		r.mu.Unlock()
		return Evidence{}, ErrBinding
	}
	r.binding[s.Claim] = b
	r.mu.Unlock()
	proof, err := r.openBinding(ctx, b, cwd, "router", &thread)
	if err != nil {
		r.closeBinding(b)
	}
	return proof, err
}

func (r *Runtime) Inspect(ctx context.Context, claim string) (Evidence, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[claim]
	if b == nil || !b.proof.Verified {
		if r.worker != nil {
			return r.worker.Inspect(ctx, claim)
		}
		return Evidence{}, ErrUnavailable
	}
	if b.rpc != nil {
		select {
		case <-b.rpc.Done():
			return Evidence{}, ErrUnavailable
		default:
		}
	}
	return b.proof, nil
}

func (r *Runtime) Input(ctx context.Context, s Spec, text string, images ...Image) (Evidence, error) {
	if s.Claim == "" && r.worker != nil {
		return r.worker.Input(ctx, s, text, images...)
	}
	if s.Claim == "" {
		s.Claim = s.Session
	}
	r.mu.Lock()
	b := r.binding[s.Claim]
	if b == nil || b.proof.Session != s.Session || !b.proof.Verified {
		r.mu.Unlock()
		return Evidence{}, ErrBinding
	}
	if r.mode == "mock" {
		proof := b.proof
		r.mu.Unlock()
		proof.Work, proof.State = s.Work, "delivered"
		return proof, nil
	}
	if r.role == "worker" && (!b.delegate || b.reserved != "") {
		r.mu.Unlock()
		return Evidence{}, ErrBusy
	}
	r.mu.Unlock()
	var proof Evidence
	var err error
	if r.caps.Backend == "exec" {
		proof, err = r.execTurn(ctx, b, text, images...)
	} else {
		proof, err = r.startTurn(ctx, b, text, s, images...)
	}
	if err != nil {
		return Evidence{}, err
	}
	proof.Work, proof.State = s.Work, "delivered"
	return proof, nil
}

func (r *Runtime) turn(s Spec) (agentadapter.Session, Evidence, error) {
	if r.worker != nil && (s.Task != "" || s.Claim == "") {
		if s.Claim == "" {
			s.Claim = s.Session
		}
		return r.worker.turn(s)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[s.Claim]
	if b == nil || b.rpc == nil || s.Session != b.proof.Session || s.Task != b.proof.Task || b.proof.Turn == "" || !b.active {
		return nil, Evidence{}, ErrBinding
	}
	if s.InboxItem != "" {
		b.inboxItem, b.inboxOffset = s.InboxItem, 0
	}
	return b.rpc, b.proof, nil
}

func (r *Runtime) Steer(ctx context.Context, s Spec, text string) (Evidence, error) {
	rpc, proof, err := r.turn(s)
	if err != nil {
		return Evidence{}, err
	}
	turn, err := rpc.SteerTurn(ctx, proof.Thread, proof.Turn, text)
	if err != nil {
		return Evidence{}, err
	}
	if turn != proof.Turn {
		return Evidence{}, ErrBinding
	}
	return proof, nil
}

func (r *Runtime) Interrupt(ctx context.Context, s Spec, expectedTurn string) error {
	rpc, proof, err := r.turn(s)
	if err != nil {
		return err
	}
	if !proof.Verified || !proof.Owned || proof.Claim != s.Claim || proof.Turn != expectedTurn {
		return ErrBinding
	}
	owner := r
	if r.worker != nil && (s.Task != "" || s.Claim == "") {
		owner = r.worker
	}
	owner.mu.Lock()
	key := s.Claim
	if key == "" {
		key = s.Session
	}
	if b := owner.binding[key]; b != nil && b.proof.Turn == proof.Turn {
		b.interrupting = true
		if b.commandApproval != nil {
			b.commandApproval.cancel()
		}
	}
	owner.mu.Unlock()
	return rpc.InterruptTurn(ctx, proof.Thread, proof.Turn)
}

func (r *Runtime) Reconcile(ctx context.Context, s Spec) (Evidence, error) {
	if s.Task != "" && r.store != nil {
		proof, err := r.store.Load(s.Claim)
		if err == nil && proof.Verified && proof.Owned && proof.Task == s.Task && proof.Session == s.Session {
			return proof, nil
		}
	}
	proof, err := r.Inspect(ctx, s.Claim)
	if err != nil {
		return Evidence{}, err
	}
	if s.Session != "" && proof.Session != s.Session || proof.Task != s.Task {
		return Evidence{}, ErrBinding
	}
	return proof, nil
}

func (r *Runtime) Refresh(ctx context.Context, s Spec, token string) error {
	if r.worker != nil && (s.Task != "" || s.Claim == "") {
		return r.worker.Refresh(ctx, s, token)
	}
	if s.Claim == "" {
		s.Claim = s.Session
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[s.Claim]
	if b == nil || s.Session != b.proof.Session || s.Task != "" && b.proof.Task != "" && s.Task != b.proof.Task || token == "" {
		return ErrBinding
	}
	b.token = token
	if r.role == "worker" && s.MemberEpoch > 0 {
		b.preserveWorkerSessionApproval(s)
		b.proof.MemberEpoch = s.MemberEpoch
	}
	if s.Worker != "" {
		b.proof.Worker = s.Worker
	}
	if s.Space != "" {
		b.proof.Space = s.Space
		b.proof.Scope = s.Scope
	}
	return nil
}

func (r *Runtime) Close() {
	if r.worker != nil {
		r.worker.Close()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	for _, b := range r.binding {
		r.closeBindingLocked(b)
	}
}

// RetireRouter closes a finished Router after its current turn can receive the finish reply.
func (r *Runtime) RetireRouter(s Spec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.binding[s.Claim]
	if b == nil || b.proof.Session != s.Session || b.proof.Space != s.Space {
		return
	}
	b.retired = true
	b.sessionApprovalID = ""
	if b.commandApproval != nil {
		b.commandApproval.cancel()
	}
	if !b.active && !b.startingTurn {
		r.closeBindingLocked(b)
	}
}

// InvalidateCredentials clears all live grants while the daemon reconciles
// the new Server epoch. The session and active native turn are preserved.
func (r *Runtime) InvalidateCredentials() {
	if r.worker != nil {
		r.worker.InvalidateCredentials()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.binding {
		b.token = ""
		if r.role == "worker" {
			b.sessionApprovalID = ""
		}
	}
}

func (r *Runtime) ProofHash(s Spec) (string, error) {
	if r.worker == nil {
		return "", ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	defer wr.mu.Unlock()
	b := wr.binding[s.Session]
	if b == nil || !b.proof.Verified || s.Task == "" || b.proof.Task != s.Task || b.proof.Claim != s.Claim || b.attachProof == "" {
		return "", ErrBinding
	}
	hash := sha256.Sum256([]byte(b.attachProof))
	return hex.EncodeToString(hash[:]), nil
}
