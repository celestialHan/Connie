// Package localsession handles this machine's session inventory and CLI binding files.
package localsession

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"connie/server/internal/privatefs"
)

type Binding struct {
	Epoch        int64           `json:"membership_epoch,omitempty"`
	Session      string          `json:"session_id"`
	Space        string          `json:"space_id,omitempty"`
	Worker       string          `json:"worker_id,omitempty"`
	Origin       string          `json:"server"`
	Registration string          `json:"registration"`
	CWD          string          `json:"cwd"`
	Name         string          `json:"display_name,omitempty"`
	Mode         string          `json:"attach_mode"`
	State        string          `json:"state"`
	Request      string          `json:"request_id"`
	Tool         string          `json:"tool,omitempty"`
	Task         string          `json:"task_id,omitempty"`
	Claim        string          `json:"claim_id,omitempty"`
	Seq          int64           `json:"seq"`
	Pending      json.RawMessage `json:"pending_report,omitempty"`
	PendingClaim string          `json:"pending_claim,omitempty"`
	ClaimRequest string          `json:"claim_request,omitempty"`
}

var bindingPart = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

func LockBinding(home, daemon, session string, create bool) (string, *os.File, error) {
	if !bindingPart.MatchString(daemon) || !bindingPart.MatchString(session) {
		return "", nil, errors.New("invalid binding identity")
	}
	dir := filepath.Join(home, "sessions")
	for _, path := range []string{dir, filepath.Join(dir, daemon), filepath.Join(dir, daemon, session)} {
		if create {
			if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
				return "", nil, err
			}
		}
		if err := privatefs.CheckDirectory(path); err != nil {
			return "", nil, err
		}
		dir = path
	}
	lock, err := privatefs.Lock(filepath.Join(dir, "lock"), false)
	return filepath.Join(dir, "binding.json"), lock, err
}

func Tool(value string) string {
	switch value {
	case "", "codex":
		return "codex"
	case "claude_code", "trae":
		return value
	default:
		return ""
	}
}
