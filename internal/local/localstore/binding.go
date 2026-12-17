package localstore

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"connie/internal/pkg/privatefs"
)

type Binding struct {
	GuidancePending bool            `json:"guidance_pending,omitempty"`
	Epoch           int64           `json:"membership_epoch,omitempty"`
	Session         string          `json:"session_id"`
	Space           string          `json:"space_id,omitempty"`
	Worker          string          `json:"worker_id,omitempty"`
	Origin          string          `json:"server"`
	Registration    string          `json:"registration"`
	CWD             string          `json:"cwd"`
	Name            string          `json:"display_name,omitempty"`
	Mode            string          `json:"attach_mode"`
	State           string          `json:"state"`
	Request         string          `json:"request_id"`
	Tool            string          `json:"tool,omitempty"`
	Task            string          `json:"task_id,omitempty"`
	Claim           string          `json:"claim_id,omitempty"`
	Seq             int64           `json:"seq"`
	Pending         json.RawMessage `json:"pending_report,omitempty"`
	PendingClaim    string          `json:"pending_claim,omitempty"`
	ClaimRequest    string          `json:"claim_request,omitempty"`
}

var bindingPart = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// ReadBinding reads a snapshot without locking. Binding writes replace the file atomically.
func ReadBinding(home, daemon, session string) (Binding, error) {
	dir, err := bindingDirectory(home, daemon, session, false)
	if err != nil {
		return Binding{}, err
	}
	var binding Binding
	err = privatefs.ReadJSON(filepath.Join(dir, "binding.json"), &binding)
	return binding, err
}

func LockBinding(home, daemon, session string, create bool) (string, *os.File, error) {
	dir, err := bindingDirectory(home, daemon, session, create)
	if err != nil {
		return "", nil, err
	}
	lock, err := privatefs.Lock(filepath.Join(dir, "lock"), false)
	return filepath.Join(dir, "binding.json"), lock, err
}

func bindingDirectory(home, daemon, session string, create bool) (string, error) {
	if !bindingPart.MatchString(daemon) || !bindingPart.MatchString(session) {
		return "", errors.New("invalid binding identity")
	}
	dir := filepath.Join(home, "sessions")
	for _, path := range []string{dir, filepath.Join(dir, daemon), filepath.Join(dir, daemon, session)} {
		if create {
			if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
				return "", err
			}
		}
		if err := privatefs.CheckDirectory(path); err != nil {
			return "", err
		}
		dir = path
	}
	return dir, nil
}
