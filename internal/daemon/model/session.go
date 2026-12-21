package model

// SessionRef identifies a local session. The Daemon resolves membership and
// credentials from its stored binding.
type SessionRef struct {
	Origin, Space, Session string
}

type Registration struct {
	SessionRef
	CWD, AgentType, Name, RequestID string
}

type InboxQuery struct {
	Item, After, Ack string
	AckMore          []string
}

type TaskReport struct {
	Task, RequestID, Kind, Seq, Summary, Outcome string
}
