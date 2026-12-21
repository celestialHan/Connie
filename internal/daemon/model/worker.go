package model

import "encoding/json"

type Worker struct {
	ID      string          `json:"worker_id"`
	Space   string          `json:"space_id"`
	Session string          `json:"session_id"`
	Daemon  string          `json:"daemon_id"`
	CWD     string          `json:"cwd"`
	State   string          `json:"state"`
	Scope   json.RawMessage `json:"scope"`
	Epoch   int64           `json:"membership_epoch,omitempty"`
}
