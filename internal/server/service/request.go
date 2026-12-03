package service

import (
	"context"
	"database/sql"

	"connie/internal/server/model"
	imservice "connie/internal/server/service/im"
	"connie/internal/server/service/internal/collab"
	"connie/internal/server/service/member"
	"connie/internal/server/service/space"
	"connie/internal/server/service/task"
)

type spaceOperations = space.Request
type memberOperations = member.Request
type taskOperations = task.Request

type Request struct {
	IMProjects imservice.Projects
	*collab.State
	spaceOperations
	memberOperations
	taskOperations
}

func NewRequest(input *model.CollabInput, registry map[string]model.Object, epoch string, routes []model.Route, activity func(daemon string) (string, string),
	query func(ctx context.Context, query string, args ...any) (*sql.Rows, error)) *Request {
	state := &collab.State{CollabInput: input, Registry: registry, Epoch: epoch, Routes: routes, Activity: activity, QueryContext: query}
	c := &Request{State: state}
	c.spaceOperations = space.Request{State: state, Dependencies: c}
	c.memberOperations = member.Request{State: state, Dependencies: c}
	c.taskOperations = task.Request{State: state, Dependencies: c}
	return c
}

func Registration(v any) bool           { return collab.CollabRegistration(v) }
func Digest(raw []byte) string          { return collab.CollabDigest(raw) }
func RandomID() string                  { return collab.RandomCollabID() }
func ValidMediaType(v any) bool         { return collab.ValidMediaType(v) }
func ValidLogicalSession(v string) bool { return collab.LogicalSession.MatchString(v) }

var BindingConflict = collab.BindingConflict
var StaleCooperativeCredential = collab.StaleCooperativeCredential

const Cooperative = collab.Cooperative

func RedactBootstrapBearer(candidate string, registry map[string]model.Object, lengths []int, legacy bool) string {
	return collab.RedactBootstrapBearer(candidate, registry, lengths, legacy)
}

const TokenTTL = collab.CollabTTL
const MaxCooperativeInboxItem = collab.MaxCooperativeInboxItem

func WorkerSubject(daemon, owner, session, space string) string {
	return collab.CollabWorkerSubject(daemon, owner, session, space)
}

func (c *Request) Begin(tx *sql.Tx, now int64) {
	c.Tx, c.Now = tx, now
}
