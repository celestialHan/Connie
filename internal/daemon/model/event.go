// Package model defines data shared by Daemon services.
package model

import "encoding/json"

type TaskData struct {
	ID     string          `json:"task_id"`
	Space  string          `json:"space_id"`
	Worker string          `json:"worker_id"`
	Text   string          `json:"instruction"`
	Scope  json.RawMessage `json:"scope"`
}

type MessageImage struct {
	ID        string `json:"image_id"`
	MediaType string `json:"media_type"`
	Size      int    `json:"size"`
	Hash      string `json:"hash"`
}

type Event struct {
	Images       []MessageImage  `json:"images,omitempty"`
	Scope        json.RawMessage `json:"scope"`
	TaskData     TaskData        `json:"task"`
	Worker       string          `json:"worker_id"`
	CWD          string          `json:"cwd"`
	Role         string          `json:"role"`
	AgentType    string          `json:"tool"`
	Reason       string          `json:"reason"`
	Expiry       int64           `json:"expires_at"`
	LaunchState  string          `json:"launch_state"`
	Ticket       string          `json:"approval_ticket"`
	Binding      string          `json:"binding_hash"`
	ID           string          `json:"work_id"`
	Daemon       string          `json:"daemon_id"`
	Claim        string          `json:"claim_id"`
	Space        string          `json:"space_id"`
	Session      string          `json:"session_id"`
	SessionName  string          `json:"session_name,omitempty"`
	Task         string          `json:"task_id"`
	Spawn        string          `json:"spawn_id"`
	Launch       string          `json:"launch_id"`
	Kind         string          `json:"kind"`
	State        string          `json:"state"`
	Detail       string          `json:"detail_cursor"`
	Delivery     string          `json:"delivery_state"`
	SenderRole   string          `json:"sender_role,omitempty"`
	Reference    string          `json:"item_id,omitempty"`
	ReplyID      string          `json:"reply_id,omitempty"`
	MessageID    string          `json:"message_id"`
	SourceItem   string          `json:"source_item_id"`
	TargetRole   string          `json:"target_role"`
	Notification bool            `json:"notification_only"`
	Approval     string          `json:"approval_id"`
	Rewake       bool            `json:"requires_rewake"`
	LastSeq      int64           `json:"last_seq"`
	Text         string          `json:"text"`
	Origin       json.RawMessage `json:"origin"`
	ReplyTo      json.RawMessage `json:"reply_to"`
	Instruction  string          `json:"instruction"`

	RemindAt    int64  `json:"remind_at,omitempty"`
	Cursor      int64  `json:"cursor,omitempty"`
	InboxWorker string `json:"inbox_worker_id"`
	InboxEpoch  int64  `json:"membership_epoch"`
}

// EventBatch carries a complete push range or one page of an HTTP snapshot.
type EventBatch struct {
	After              *int64 `json:"after,omitempty"`
	CooperativeNotices bool   `json:"cooperative_notices"`
	Items, Claims      []json.RawMessage
	Epoch              string `json:"server_epoch"`
	Next               string `json:"next_page_cursor"`
	More               bool   `json:"has_more"`
	Complete           bool   `json:"scan_complete"`
	Cursor             int64  `json:"next_cursor"`
	Checkpoint         int64  `json:"checkpoint_after"`
}
