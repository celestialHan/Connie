package ipc

import (
	"bytes"
	"context"
	"encoding/json"
)

// SessionRequest contains caller intent only. The Daemon resolves membership,
// claims and credentials from its own store.
type SessionRequest struct {
	Origin      string   `json:"origin,omitempty"`
	Operation   string   `json:"operation,omitempty"`
	Session     string   `json:"session_id,omitempty"`
	Space       string   `json:"space_id,omitempty"`
	RequestID   string   `json:"request_id,omitempty"`
	Mode        string   `json:"mode,omitempty"`
	AgentType   string   `json:"tool,omitempty"`
	CWD         string   `json:"cwd,omitempty"`
	Name        string   `json:"name,omitempty"`
	ProjectName string   `json:"project_name,omitempty"`
	Target      string   `json:"target,omitempty"`
	Text        string   `json:"text,omitempty"`
	ReplyTo     string   `json:"reply_to,omitempty"`
	Ack         string   `json:"ack,omitempty"`
	AckMore     []string `json:"ack_more,omitempty"`
	Item        string   `json:"item,omitempty"`
	After       string   `json:"after,omitempty"`
	Task        string   `json:"task_id,omitempty"`
	Kind        string   `json:"kind,omitempty"`
	Seq         string   `json:"seq,omitempty"`
	Summary     string   `json:"summary,omitempty"`
	Evidence    string   `json:"evidence,omitempty"`
	Outcome     string   `json:"outcome,omitempty"`
	State       string   `json:"state,omitempty"`
	File        string   `json:"file,omitempty"`
}

func CallSession(ctx context.Context, path, token string, r SessionRequest) (map[string]any, error) {
	return callSession(ctx, path, "/session", token, r)
}

func CallWorker(ctx context.Context, path, key string, r SessionRequest) (map[string]any, error) {
	return callSession(ctx, path, "/worker", key, r)
}

func callSession(ctx context.Context, path, route, token string, r SessionRequest) (map[string]any, error) {
	var raw json.RawMessage
	if err := call(ctx, path, route, token, r, &raw, AgentLimit); err != nil {
		return nil, err
	}
	var out map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	err := decoder.Decode(&out)
	return out, err
}
