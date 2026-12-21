package model

type Evidence struct {
	Summary     string `json:"summary,omitempty"`
	SessionName string `json:"-"`
	Spec
	Thread   string `json:"thread_id,omitempty"`
	Turn     string `json:"turn_id,omitempty"`
	Source   string `json:"source"`
	State    string `json:"state"`
	Verified bool   `json:"verified"`
	Owned    bool   `json:"owned"`
	Visible  bool   `json:"visible,omitempty"`
}

type AgentReply struct {
	Worker                                               string `json:",omitempty"`
	MemberEpoch                                          int64  `json:",omitempty"`
	Space, Claim, Session, Thread, Turn, MessageID, Text string
	Outcome                                              string `json:",omitempty"`
}
