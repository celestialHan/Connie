package agentadapter

import (
	"context"
	"encoding/json"
)

// Session is the host's connection to a local agent. Host policy checks use
// the reported identity and configuration before allowing a turn to run.
type Session interface {
	Initialize(ctx context.Context) (Identity, error)
	Initialized(ctx context.Context) error
	ReadConfig(ctx context.Context, cwd string) (Config, error)
	ListThreads(ctx context.Context, cwd string) (ThreadPage, error)
	StartThread(ctx context.Context, params map[string]any) (ThreadDetails, error)
	ResumeThread(ctx context.Context, params map[string]any) (ThreadDetails, error)
	StartTurn(ctx context.Context, thread, text, localWorkspace string, paths ...string) (string, error)
	SteerTurn(ctx context.Context, thread, turn, text string) (string, error)
	InterruptTurn(ctx context.Context, thread, turn string) error
	Done() <-chan struct{}
	Close()
}

type Identity struct{ UserAgent, CodexHome string }

type Config struct {
	Approval         string `json:"approval_policy"`
	Reviewer         string `json:"approvals_reviewer"`
	Sandbox          string `json:"sandbox_mode"`
	Search           string `json:"web_search"`
	Features         map[string]*bool
	MCP              map[string]json.RawMessage `json:"mcp_servers"`
	ShellEnvironment struct {
		Set map[string]string
	} `json:"shell_environment_policy"`
}

type ThreadPage struct {
	Data []struct {
		ID, CWD   string
		Ephemeral bool
	}
	NextCursor string
}

type ThreadDetails struct {
	Thread struct {
		ID, CWD string
		Status  struct{ Type string }
	}
	CWD, ApprovalPolicy   string
	RuntimeWorkspaceRoots []string
	Sandbox               struct {
		Type                string
		NetworkAccess       bool
		WritableRoots       []string
		ExcludeTmpdirEnvVar bool
		ExcludeSlashTmp     bool
	}
}
