package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"connie/internal/infra/privatefs"
	"connie/internal/serverapi"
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
	AgentType       string          `json:"tool,omitempty"`
	Task            string          `json:"task_id,omitempty"`
	Claim           string          `json:"claim_id,omitempty"`
	Seq             int64           `json:"seq"`
	Pending         json.RawMessage `json:"pending_report,omitempty"`
	PendingClaim    string          `json:"pending_claim,omitempty"`
	ClaimRequest    string          `json:"claim_request,omitempty"`
}

func (s *Store) SaveBinding(daemon string, binding Binding) error {
	return s.Transaction(func(t *Tx) error { return t.SaveBinding(daemon, binding) })
}

func (t *Tx) SaveBinding(daemon string, binding Binding) error {
	if !serverapi.ValidID(daemon) || !serverapi.ValidID(binding.Session) {
		return errors.New("invalid binding identity")
	}
	return t.Save(Bindings, daemon+"/"+binding.Session, binding)
}

// ReadBinding returns a zero binding when the session has never been attached.
// Import an old private file once. Even a detached SQLite row takes precedence.
func (s *Store) ReadBinding(home, daemon, session string) (Binding, error) {
	if !serverapi.ValidID(daemon) || !serverapi.ValidID(session) {
		return Binding{}, errors.New("invalid binding identity")
	}
	var b Binding
	key := daemon + "/" + session
	err := s.Transaction(func(t *Tx) error {
		found, err := t.Get(Bindings, key, &b)
		if err != nil || found || home == "" {
			return err
		}
		dir := home
		for _, part := range []string{"sessions", daemon, session} {
			dir = filepath.Join(dir, part)
			if err := privatefs.CheckDirectory(dir); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			}
		}
		err = privatefs.ReadJSON(filepath.Join(dir, "binding.json"), &b)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if b.Session != session || b.Origin == "" || b.Mode != "cooperative" {
			return errors.New("invalid legacy binding")
		}
		return t.Save(Bindings, key, b)
	})
	if err != nil {
		return Binding{}, err
	}
	return b, nil
}
