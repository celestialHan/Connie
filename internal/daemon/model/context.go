package model

type WorkerContext struct {
	Space ProjectContext `json:"space"`
	Tasks []TaskContext  `json:"tasks"`
}

type Scope struct {
	Directories []string `json:"directories"`
	Actions     []string `json:"actions"`
}

type ProjectContext struct {
	ID               string `json:"space_id"`
	Name             string `json:"name"`
	Scope            Scope  `json:"scope"`
	Owner            string `json:"owner_id"`
	Daemon           string `json:"daemon_id"`
	State            string `json:"state"`
	Initiator        string `json:"initiator"`
	SessionName      string `json:"session_name,omitempty"`
	DisplayName      string `json:"display_name,omitempty"`
	Summary          string `json:"summary,omitempty"`
	AutoApproveSpawn *bool  `json:"auto_approve_spawn,omitempty"`
	SpawnVerified    *bool  `json:"spawn_verified,omitempty"`
	DeletedAt        int64  `json:"deleted_at,omitempty"`
}

type TaskContext struct {
	ID                   string      `json:"task_id"`
	Space                string      `json:"space_id"`
	Worker               string      `json:"worker_id"`
	Title                string      `json:"title,omitempty"`
	Instruction          string      `json:"instruction"`
	Scope                Scope       `json:"scope"`
	State                string      `json:"state"`
	Claim                string      `json:"claim_id"`
	Queued               bool        `json:"queued"`
	CancelRequested      bool        `json:"cancel_requested"`
	Epoch                int64       `json:"membership_epoch"`
	CreatedAt            int64       `json:"created_at"`
	HostMode             string      `json:"host_mode,omitempty"`
	ExecutionMode        string      `json:"execution_mode,omitempty"`
	Session              string      `json:"session_id,omitempty"`
	Turn                 string      `json:"turn_id,omitempty"`
	StartedAt            int64       `json:"started_at,omitempty"`
	FinishedAt           int64       `json:"finished_at,omitempty"`
	CheckedUntil         int64       `json:"execution_checked_until,omitempty"`
	CompletionBasis      string      `json:"completion_basis,omitempty"`
	SelfReportedFinished bool        `json:"self_reported_finished,omitempty"`
	RevokedBeforeStart   bool        `json:"revoked_before_start,omitempty"`
	ExecutionStopped     bool        `json:"execution_stopped,omitempty"`
	ResultAt             int64       `json:"result_at,omitempty"`
	ResultReceived       bool        `json:"result_received,omitempty"`
	ResultConflict       bool        `json:"result_conflict,omitempty"`
	Result               *TaskResult `json:"result,omitempty"`
}

// Evidence depends on the runtime or the cooperative self-report format.
type TaskResult struct {
	Kind        string        `json:"kind"`
	Summary     string        `json:"summary,omitempty"`
	Evidence    *TaskEvidence `json:"evidence,omitempty"`
	ArtifactIDs []string      `json:"artifact_ids,omitzero"`
}

type TaskEvidence struct {
	Task         string `json:"task_id"`
	Claim        string `json:"claim_id"`
	Session      string `json:"session_id"`
	State        string `json:"state"`
	Turn         string `json:"turn_id,omitempty"`
	Verified     *bool  `json:"verified,omitempty"`
	Source       string `json:"source,omitempty"`
	Epoch        int64  `json:"membership_epoch,omitempty"`
	WorkFinished *bool  `json:"work_finished,omitempty"`
}
