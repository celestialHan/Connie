package model

import "encoding/json"

// Spec carries one Agent operation. Only fields needed for recovery may be persisted.
type Spec struct {
	WorkerRole string          `json:"worker_role,omitempty"`
	Credential string          `json:"-"`
	Space      string          `json:"space_id,omitempty"`
	Scope      json.RawMessage `json:"scope,omitempty"`
	Claim      string          `json:"claim_id"`
	Session    string          `json:"session_id"`
	Task       string          `json:"task_id,omitempty"`
	Work       string          `json:"work_id,omitempty"`
	Launch     string          `json:"launch_id,omitempty"`
	CWD        string          `json:"cwd,omitempty"`
	Text       string          `json:"-"`

	ReplyMessageID string `json:"-"`
	InboxItem      string `json:"-"`
	ApprovalReview string `json:"-"`
	Worker         string `json:"-"`
	MemberEpoch    int64  `json:"-"`
	ApprovedSpawn  bool   `json:"-"`
}

// Execution tracks a Router, Worker launch or task across daemon restarts.
type Execution struct {
	Turn          string `json:"turn_id,omitempty"`
	Worker        string `json:"worker_id,omitempty"`
	Kind          string `json:"kind,omitempty"`
	InterruptSent bool   `json:"interrupt_sent,omitempty"`
	Cancel        bool   `json:"cancel_requested,omitempty"`
	Spec
	ID                string `json:"id"`
	Space             string `json:"space_id"`
	State             string `json:"state"`
	Seq               int64  `json:"seq"`
	ControllerGrant   string `json:"controller_grant,omitempty"`
	PendingStartSeq   int64  `json:"pending_start_seq,omitempty"`
	CredentialPending bool   `json:"credential_pending,omitempty"`
	ReconcileEpoch    string `json:"reconcile_epoch,omitempty"`
	NativeThread      string `json:"native_thread_id,omitempty"`
}

// ExecutionRef compares execution identity without credentials or launch options.
type ExecutionRef struct {
	space, claim, session string
}

func (s Spec) ExecutionRef() ExecutionRef {
	return ExecutionRef{s.Space, s.Claim, s.Session}
}

func (ref ExecutionRef) ProjectID() string { return ref.space }
