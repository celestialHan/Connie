package agentadapter

import (
	"context"
	"encoding/json"
)

// Session is the host's connection to a local agent. Host policy checks use
// the reported identity and configuration before allowing a turn to run.
type Session interface {
	Initialize(context.Context) (Identity, error)
	Initialized(context.Context) error
	ReadConfig(context.Context, string) (Config, error)
	ListThreads(context.Context, string) (ThreadPage, error)
	StartThread(context.Context, map[string]any) (ThreadDetails, error)
	ResumeThread(context.Context, map[string]any) (ThreadDetails, error)
	StartTurn(context.Context, string, string, string) (string, error)
	SteerTurn(context.Context, string, string, string) (string, error)
	InterruptTurn(context.Context, string, string) error
	Done() <-chan struct{}
	Close()
}

type Identity struct{ UserAgent, CodexHome string }

type Config struct {
	Approval string `json:"approval_policy"`
	Reviewer string `json:"approvals_reviewer"`
	Sandbox  string `json:"sandbox_mode"`
	Search   string `json:"web_search"`
	Features map[string]*bool
	MCP      map[string]json.RawMessage `json:"mcp_servers"`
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
