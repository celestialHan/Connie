package adapter

import (
	"context"
	"encoding/json"
	"os/exec"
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

func StartCodex(ctx context.Context, cmd *exec.Cmd, handler Handler, events Notifications) (Session, error) {
	return start(ctx, cmd, handler, events)
}

func (c *Client) Initialize(ctx context.Context) (Identity, error) {
	var result Identity
	err := c.Call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "connie", "title": "Connie", "version": "1.0.0"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}, &result)
	return result, err
}

func (c *Client) Initialized(ctx context.Context) error {
	return c.Notify(ctx, "initialized", nil)
}

func (c *Client) ReadConfig(ctx context.Context, cwd string) (Config, error) {
	var response struct{ Config Config }
	err := c.Call(ctx, "config/read", map[string]any{"includeLayers": false, "cwd": cwd}, &response)
	return response.Config, err
}

func (c *Client) ListThreads(ctx context.Context, cwd string) (ThreadPage, error) {
	var page ThreadPage
	err := c.Call(ctx, "thread/list", map[string]any{"cwd": cwd, "limit": 2, "archived": false}, &page)
	return page, err
}

func (c *Client) StartThread(ctx context.Context, params map[string]any) (ThreadDetails, error) {
	var response ThreadDetails
	err := c.Call(ctx, "thread/start", params, &response)
	return response, err
}

func (c *Client) ResumeThread(ctx context.Context, params map[string]any) (ThreadDetails, error) {
	var response ThreadDetails
	err := c.Call(ctx, "thread/resume", params, &response)
	return response, err
}

func (c *Client) StartTurn(ctx context.Context, thread, text, localWorkspace string, paths ...string) (string, error) {
	input := textInput(text)
	if len(paths) != 0 && text == "" {
		input = nil
	}
	for _, path := range paths {
		input = append(input, map[string]any{"type": "localImage", "path": path})
	}
	var response struct{ Turn struct{ ID string } }
	params := map[string]any{"threadId": thread, "input": input}
	if localWorkspace != "" {
		// A resumed thread may have started with the local environment disabled.
		params["environments"] = []map[string]any{{
			"environmentId": "local", "cwd": localWorkspace, "runtimeWorkspaceRoots": []string{localWorkspace},
		}}
	}
	err := c.Call(ctx, "turn/start", params, &response)
	return response.Turn.ID, err
}

func (c *Client) SteerTurn(ctx context.Context, thread, turn, text string) (string, error) {
	var ack struct{ TurnID string }
	err := c.Call(ctx, "turn/steer", map[string]any{"threadId": thread, "expectedTurnId": turn, "input": textInput(text)}, &ack)
	return ack.TurnID, err
}

func (c *Client) InterruptTurn(ctx context.Context, thread, turn string) error {
	return c.Call(ctx, "turn/interrupt", map[string]string{"threadId": thread, "turnId": turn}, nil)
}

func textInput(text string) []map[string]any {
	return []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}}
}
