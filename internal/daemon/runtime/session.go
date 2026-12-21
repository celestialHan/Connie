package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"connie/internal/daemon/runtime/adapter"
	"connie/internal/identity"
)

type Config struct {
	Environment *Environment
	LaunchPolicy
	Env       []string
	OnCommand func(ctx context.Context, command json.RawMessage) map[string]string
	Events    Notifications
}

type Notifications struct {
	StreamText bool
	Handle     func(event Event)
}

type EventKind uint8

const (
	ItemStarted EventKind = iota + 1
	TextDelta
	FinalAnswer
	TurnCompleted
)

type Event struct {
	Kind                     EventKind
	ThreadID, TurnID, ItemID string
	Text, State              string
	Commentary, ResetText    bool
}

type Image struct {
	MediaType string
	Bytes     []byte
}

// Input is ready for an existing Agent session. Steer targets its active turn.
type Input struct {
	Text   string
	Images []Image
	Steer  bool
}

type DeliveryResult struct {
	Status DeliveryStatus
	Turn   string
}

type DeliveryStatus uint8

const (
	Unconfirmed DeliveryStatus = iota
	Deferred
	Rejected
	Delivered
)

// Session is an opaque handle. Only Service can drive the verified transport.
type Session struct {
	rpc           adapter.Session
	cwd, approval string
	write         bool
}

var serverName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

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
	"-c", `web_search="disabled"`,
	"-c", "features.apps=false", "-c", "features.remote_plugin=false", "-c", "features.tool_suggest=false",
}

func sandboxMode(workspaceWrite bool) string {
	if workspaceWrite {
		return "workspace-write"
	}
	return "read-only"
}

// OpenSession limits the initial handshake to ctx. The connection remains open
// until CloseSession or cancellation of lifetime.
func (service) OpenSession(lifetime, ctx context.Context, cfg Config) (*Session, error) {
	if cfg.Environment == nil || !cfg.Environment.verified {
		return nil, ErrUnavailable
	}
	return openSession(lifetime, ctx, cfg)
}

func openSession(lifetime, ctx context.Context, cfg Config) (*Session, error) {
	cwd, workspaceWrite := cfg.CWD, cfg.WorkspaceWrite
	if cfg.RequestApproval && !workspaceWrite {
		return nil, ErrBinding
	}
	approval := "never"
	if cfg.RequestApproval {
		approval = "on-request"
	}
	args := []string{"app-server", "--listen", "stdio://", "-c", "memories.generate_memories=false", "-c", "memories.use_memories=false", "-c", "features.multi_agent=false"}
	var shellHome string
	if workspaceWrite {
		var err error
		shellHome, err = os.UserHomeDir()
		if err != nil || !filepath.IsAbs(shellHome) {
			return nil, ErrUnavailable
		}
		quotedHome, _ := json.Marshal(shellHome)
		args = append(args, "-c", "approval_policy="+strconv.Quote(approval), "-c", `approvals_reviewer="user"`)
		args = append(args, workspaceWritePolicy...)
		if len(cfg.Servers) == 0 {
			args = append(args, "-c", "mcp_servers={}")
		}
		args = append(args, "-c", "shell_environment_policy.set.HOME="+string(quotedHome))
		if cfg.DisableSkills {
			args = append(args, "-c", "features.skills=false")
		}
	} else {
		args = append(args, readOnlyPolicy...)
		// A TOML table override merges with existing entries. Disable the
		// selected services individually before a read-only process starts.
		for name := range cfg.Servers {
			if !serverName.MatchString(name) {
				return nil, ErrBinding
			}
			args = append(args, "-c", "mcp_servers."+name+".enabled=false")
		}
	}
	cmd, err := cfg.Environment.command(lifetime, cwd, args...)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(cmd.Env, cfg.Env...)
	rpc, err := adapter.StartCodex(lifetime, cmd, cfg.handler(), cfg.Events.native())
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
	if len(agent) == 0 || init.CodexHome != cfg.Environment.home || agent[0] != "connie/"+cfg.Environment.version {
		return nil, ErrBinding
	}
	if err := rpc.Initialized(ctx); err != nil {
		return nil, err
	}
	applied, err := rpc.ReadConfig(ctx, cwd)
	if err != nil {
		return nil, err
	}
	if applied.Approval != approval || applied.Sandbox != sandboxMode(workspaceWrite) || applied.Search != "disabled" || !validServers(applied.MCP, cfg.Servers, workspaceWrite) {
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
	return &Session{rpc: rpc, cwd: cwd, write: workspaceWrite, approval: approval}, nil
}

func (cfg Config) handler() adapter.Handler {
	if cfg.OnCommand == nil {
		return nil
	}
	return func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case adapter.CommandApprovalMethod:
			return cfg.OnCommand(ctx, raw), nil
		case "item/fileChange/requestApproval":
			return map[string]string{"decision": "decline"}, nil
		default:
			return nil, ErrBinding
		}
	}
}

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

func (service) WatchSessionExit(s *Session) <-chan struct{} {
	if s == nil || s.rpc == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	return s.rpc.Done()
}

func (service) CloseSession(s *Session) {
	if s != nil && s.rpc != nil {
		s.rpc.Close()
	}
}

func (service) StartThread(ctx context.Context, s *Session, instruction string) (string, error) {
	return s.startThread(ctx, instruction, false)
}

func (s *Session) startThread(ctx context.Context, instruction string, ephemeral bool) (string, error) {
	if s == nil || s.rpc == nil {
		return "", ErrBinding
	}
	cwd, workspaceWrite := s.cwd, s.write
	params := map[string]any{"dynamicTools": []any{}}
	if ephemeral {
		params["ephemeral"] = true
	} else {
		params["developerInstructions"] = instruction
	}
	if workspaceWrite {
		// Omit environments to keep Codex's default local shell environment.
		params["runtimeWorkspaceRoots"] = []string{cwd}
	} else {
		params["environments"] = []string{}
	}
	return s.openThread(ctx, false, params)
}

func (service) ResumeThread(ctx context.Context, s *Session, thread, instruction string) (string, error) {
	if s == nil || s.rpc == nil {
		return "", ErrBinding
	}
	cwd, workspaceWrite := s.cwd, s.write
	if thread != "" && !identity.ValidID(thread) {
		return "", ErrBinding
	}
	if thread == "" {
		// Old installs did not store the native ID. Only adopt a unique,
		// non-ephemeral thread in the specified private directory.
		page, err := s.rpc.ListThreads(ctx, cwd)
		if err != nil {
			return "", err
		}
		if page.NextCursor != "" || len(page.Data) != 1 || page.Data[0].CWD != cwd ||
			page.Data[0].Ephemeral || !identity.ValidID(page.Data[0].ID) {
			return "", ErrBinding
		}
		thread = page.Data[0].ID
	}
	params := map[string]any{"threadId": thread, "excludeTurns": true, "developerInstructions": instruction}
	if workspaceWrite {
		params["runtimeWorkspaceRoots"] = []string{cwd}
	}
	return s.openThread(ctx, true, params)
}

func (s *Session) openThread(ctx context.Context, resume bool, params map[string]any) (string, error) {
	cwd, workspaceWrite := s.cwd, s.write
	params["cwd"], params["sandbox"], params["approvalPolicy"] = cwd, sandboxMode(workspaceWrite), s.approval
	var response adapter.ThreadDetails
	var err error
	if resume {
		response, err = s.rpc.ResumeThread(ctx, params)
	} else {
		response, err = s.rpc.StartThread(ctx, params)
	}
	if err != nil {
		return "", err
	}
	if !identity.ValidID(response.Thread.ID) || response.CWD != cwd || response.ApprovalPolicy != s.approval ||
		response.Sandbox.NetworkAccess != workspaceWrite {
		return "", ErrBinding
	}
	if resume && (response.Thread.ID != params["threadId"] || response.Thread.CWD != cwd ||
		response.Thread.Status.Type != "idle") {
		return "", ErrBinding
	}
	if workspaceWrite {
		if response.Sandbox.Type != "workspaceWrite" || len(response.Sandbox.WritableRoots) != 0 ||
			!response.Sandbox.ExcludeTmpdirEnvVar || !response.Sandbox.ExcludeSlashTmp ||
			!slices.Equal(response.RuntimeWorkspaceRoots, []string{cwd}) {
			return "", ErrBinding
		}
	} else if response.Sandbox.Type != "readOnly" {
		return "", ErrBinding
	}
	return response.Thread.ID, nil
}

func (service) ReadThreadTitle(home, thread string) string { return codexThreadName(home, thread) }

// codexThreadName reads the latest user-visible title recorded for a native Codex thread.
func codexThreadName(home, thread string) string {
	if !identity.ValidID(thread) {
		return ""
	}
	return adapter.IndexedTitles(home, []string{thread})[thread]
}

func (service) StartTurn(ctx context.Context, s *Session, thread, text, workspace string, images ...string) (string, error) {
	if s == nil || s.rpc == nil || workspace != "" && (!s.write || workspace != s.cwd) {
		return "", ErrBinding
	}
	return s.rpc.StartTurn(ctx, thread, text, workspace, images...)
}

func (service) SteerTurn(ctx context.Context, s *Session, thread, turn, text string) (string, error) {
	if s == nil || s.rpc == nil {
		return "", ErrBinding
	}
	return s.rpc.SteerTurn(ctx, thread, turn, text)
}

func (service) InterruptTurn(ctx context.Context, s *Session, thread, turn string) error {
	if s == nil || s.rpc == nil {
		return ErrBinding
	}
	return s.rpc.InterruptTurn(ctx, thread, turn)
}

func (service) CheckInterruptedTurn(ctx context.Context, home, cwd, thread, turn string) bool {
	return adapter.InterruptedCodexTurn(ctx, home, cwd, thread, turn)
}

// Filter at the transport reader so clients that need only final answers
// cannot fill their notification queues with text deltas.
func acceptNativeNotification(stream bool, method string, raw json.RawMessage) bool {
	switch method {
	case "turn/completed":
		return true
	case "item/completed":
		var event struct {
			Item struct{ Type, Phase string }
		}
		return json.Unmarshal(raw, &event) == nil && event.Item.Type == "agentMessage" && event.Item.Phase == "final_answer"
	case "item/started", "item/agentMessage/delta":
		return stream
	default:
		return false
	}
}

func (n Notifications) native() adapter.Notifications {
	if n.Handle == nil {
		return adapter.Notifications{}
	}
	return adapter.Notifications{
		Accept: func(method string, raw json.RawMessage) bool {
			return acceptNativeNotification(n.StreamText, method, raw)
		},
		Handle: func(method string, raw json.RawMessage) {
			var event struct {
				ThreadID, TurnID, ItemID, Delta string
				Item                            struct{ Type, Phase, Text string }
				Turn                            struct{ ID, Status string }
			}
			if json.Unmarshal(raw, &event) != nil {
				return
			}
			out := Event{ThreadID: event.ThreadID, TurnID: event.TurnID, ItemID: event.ItemID}
			switch method {
			case "item/completed":
				if event.Item.Type != "agentMessage" || event.Item.Phase != "final_answer" || !identity.ValidID(event.TurnID) {
					return
				}
				out.Kind, out.Text = FinalAnswer, event.Item.Text
			case "item/started":
				if event.Item.Type == "" {
					return
				}
				out.Kind = ItemStarted
				out.Commentary = event.Item.Type == "agentMessage" && event.Item.Phase == "commentary"
				out.ResetText = out.Commentary || event.Item.Type != "agentMessage"
			case "item/agentMessage/delta":
				out.Kind, out.Text = TextDelta, event.Delta
			case "turn/completed":
				out.Kind, out.TurnID = TurnCompleted, event.Turn.ID
				out.State = map[string]string{"completed": "succeeded", "failed": "failed", "interrupted": "cancelled"}[event.Turn.Status]
				if out.State == "" || !identity.ValidID(out.TurnID) {
					return
				}
			default:
				return
			}
			n.Handle(out)
		},
	}
}
