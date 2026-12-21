package model

type SessionBinding struct {
	Session      string `json:"session_id,omitempty"`
	Space        string `json:"space_id,omitempty"`
	Worker       string `json:"worker_id"`
	State        string `json:"state"`
	Mode         string `json:"attach_mode,omitempty"`
	Epoch        int64  `json:"membership_epoch"`
	Instructions string `json:"collaboration_instructions,omitempty"`
}

type WorkerStatus struct {
	Worker  string `json:"worker_id"`
	Space   string `json:"space_id"`
	State   string `json:"state"`
	Visible bool   `json:"visible"`
	Reason  string `json:"reason,omitempty"`
}

type MessageReceipt struct {
	ReplyID       string `json:"reply_id,omitempty"`
	ID            string `json:"work_id,omitempty"`
	Space         string `json:"space_id"`
	Worker        string `json:"worker_id"`
	Kind          string `json:"kind"`
	CreatedAt     int64  `json:"created_at"`
	DeliveryID    string `json:"delivery_id,omitempty"`
	DeliveryState string `json:"delivery_state,omitempty"`
	SenderRole    string `json:"sender_role,omitempty"`
	From          string `json:"from,omitempty"`
	Item          string `json:"item_id,omitempty"`
}

type ReportReceipt struct {
	LastSeq int64  `json:"last_seq,omitempty"`
	State   string `json:"state,omitempty"`
	Task    string `json:"task_id,omitempty"`
}

type ArtifactReceipt struct {
	Artifact string `json:"artifact_id"`
	State    string `json:"state"`
}

type TaskClaim struct {
	Task            string `json:"task_id"`
	Claim           string `json:"claim_id"`
	Session         string `json:"session_id"`
	State           string `json:"state"`
	ExecutionMode   string `json:"execution_mode"`
	Epoch           int64  `json:"membership_epoch"`
	Instruction     string `json:"instruction"`
	Scope           Scope  `json:"scope"`
	CancelRequested bool   `json:"cancel_requested"`
}
