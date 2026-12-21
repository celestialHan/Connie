package coordination

import (
	"strings"

	"connie/internal/infra/jsonx"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	imservice "connie/internal/server/service/im"
	"connie/internal/server/service/internal/collab"
	"connie/internal/server/service/member"
	"connie/internal/server/service/space"
	"connie/internal/server/service/task"
)

type spaceOperations = space.Service
type memberOperations = member.Service
type taskOperations = task.Service

type request struct {
	IMProjects imservice.Projects
	*collab.State
	spaceOperations
	memberOperations
	taskOperations
}

func newRequest(input *model.CollabInput, registry map[string]model.Object, epoch string, activity func(daemon string) (string, string),
	tokens dal.TokenReader) *request {
	state := &collab.State{CollabInput: input, Registry: registry, Epoch: epoch, Activity: activity, Tokens: tokens}
	c := &request{State: state}
	c.spaceOperations = space.New(state, c)
	c.memberOperations = member.New(state, c)
	c.taskOperations = task.New(state, c)
	return c
}

func (rules) Registration(v any) bool { return policy.CollabRegistration(v) }

func (rules) Digest(raw []byte) string { return policy.CollabDigest(raw) }

func (rules) ValidLogicalSession(v string) bool { return policy.ValidLogicalSession(v) }

var BindingConflict = collab.BindingConflict
var StaleCooperativeCredential = collab.StaleCooperativeCredential

const Cooperative = collab.Cooperative

func (rules) RedactBootstrapBearer(candidate string, registry map[string]model.Object, lengths []int, legacy bool) string {
	return policy.RedactBootstrapBearer(candidate, registry, lengths, legacy)
}

const TokenTTL = collab.CollabTTL
const MaxCooperativeInboxItem = collab.MaxCooperativeInboxItem

func (rules) WorkerSubject(daemon, owner, session, space string) string {
	return policy.CollabWorkerSubject(daemon, owner, session, space)
}

func (c *request) Input() *model.CollabInput { return c.CollabInput }

func (c *request) GetIMSettings() (model.Object, error) {
	return c.IMProjects.GetSettings(c.Tx, c.CollabInput)
}

func (c *request) UpdateIMSettings() (model.Object, error) {
	return c.IMProjects.UpdateSettings(c.Tx, c.CollabInput)
}

// Registry indexes validated bootstrap credentials by bearer digest.
type Registry map[string]model.Object

func (rules) OwnsDevice(registry Registry, id string) bool {
	for _, reg := range registry {
		if reg["role"] == "daemon" && reg["owner_id"] == "local-user" && reg["daemon_id"] == id {
			return true
		}
	}
	return false
}

// Action describes a transaction. Device handlers only need authorization here
// because the Daemon may call back into the Server during the device request.
// Decoding failures are returned only after authentication and scope checks.
type Action struct {
	LocalUser     bool
	DecodeErr     error
	Authenticated func()
	Operation     Operation
	AuthorizeOnly bool
}

func (req *request) authorizeAction(action Action) (string, error) {
	if action.LocalUser {
		req.Auth = model.Object{"role": "user", "subject": "local-user"}
	} else if err := req.Authenticate(); err != nil {
		return "authenticate", err
	}
	if action.Authenticated != nil {
		action.Authenticated()
	}
	if req.Route.Path == "" {
		if action.DecodeErr == nil {
			return "authorize", model.NotFound
		}
		return "authorize", action.DecodeErr
	}
	if !strings.Contains(" "+req.Route.Roles+" ", " "+jsonx.Str(req.Auth, "role")+" ") {
		return "authorize", model.Forbidden
	}
	// Check the audience before sharing the operation and replay key.
	req.Route.Path = strings.TrimPrefix(req.Route.Path, model.WorkbenchRoutePrefix)
	if err := req.authorizePath(); err != nil {
		return "authorize", err
	}
	if action.DecodeErr != nil {
		return "decode", action.DecodeErr
	}
	return "transaction", nil
}
