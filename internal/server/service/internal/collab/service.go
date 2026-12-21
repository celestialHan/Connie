package collab

import "connie/internal/server/model"

// Service contains stateless policy shared by the request modules.
type Service interface {
	CollabDigest(b []byte) string
	CollabSecret(secret string, fields ...string) string
	CollabPath(v any) bool
	CollabScope(v any) bool
	Within(dir string, scope model.Object) bool
	Narrower(scope, grant model.Object) bool
	CollabRegistration(v any) bool
	ControlledEpoch(record model.Object) int64
	RouterEpoch(record model.Object) int64
	ClaimController(claim, auth model.Object, grant string) bool
	PublicClaim(claim model.Object) model.Object
	CollabWorkerSubject(daemon, owner, session, space string) string
	RandomCollabID() string
	ReportedAgentType(v any) bool
	CheckControlledAgentType(agentType string) error
	RegisteredAgentTypes(caps model.Object) []any
	HasControlledAgentType(caps model.Object, agentType string) bool
	CollabCapabilities(b model.Object, names ...string) bool
	DispatchableSpace(state any) bool
	MatchingTurn(t, e model.Object) bool
	SpawnGrant(sp model.Object, granted bool) model.Object
	WorkerInboxOperation(path string) bool
	BindWorkerInbox(data model.Object, worker string, epoch int64)
	PublicFields(value model.Object, fields ...string) model.Object
	PublicSpace(space model.Object) model.Object
	PublicTask(task model.Object) model.Object
	CleanCollabName(value string) string
	CleanNativeSessionTitle(value string) string
	WorkerSessionName(worker, candidates model.Object) string
	RedactBootstrapBearer(candidate string, registry map[string]model.Object, lengths []int, legacy bool) string
	ValidMediaType(v any) bool
	TaskTerminal(state string) bool
	ValidLogicalSession(value string) bool
	RedactBearerText(value string) string
	ReplaceBearerCandidates(value string, replace func(match string) string) string
	FindIssuedTokens(value string) []string
	ReplaceIssuedTokens(value string, replace func(match string) string) string
}

type rules struct{}

func New() Service { return rules{} }
