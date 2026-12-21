package model

import (
	"time"

	"connie/internal/infra/jsonx"
)

type LogLink struct {
	Task, Message, Executor, Agent, Thread string
}

func (l *LogLink) SetTarget(target Object) {
	if target != nil {
		l.Executor, l.Agent = jsonx.Str(target, "executor_id"), jsonx.Str(target, "agent_id")
		l.Thread = jsonx.Str(target, "threadId")
	}
}

type RequestTrace struct {
	Started   time.Time
	Stage     string
	Err       error
	Operation string
	Link      LogLink
}
