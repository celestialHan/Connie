package model

type Route struct {
	Method, Path, Roles string
	Status              int
}

const WorkbenchRoutePrefix = "workbench/"
const WorkbenchRouterApprovalRoute = WorkbenchRoutePrefix + "spaces/:space/router/command-approval"

const DaemonConnectRoute = "daemons/:daemon/connect"
const CooperativeMembershipRoute = "spaces/:space/cooperative-membership"
const LocalSessionsRoute = "spaces/:space/local-sessions"
const LocalSessionAttachRoute = LocalSessionsRoute + "/attach"
const RouterInboxRoute = "spaces/:space/inbox"
const RouterInboxItemRoute = RouterInboxRoute + "/:item"
const RouterInboxAckRoute = RouterInboxItemRoute + "/ack"
const RouterReplyRoute = "spaces/:space/messages/:item/replies"
const WorkerInboxRoute = "spaces/:space/workers/:worker/inbox"
const WorkerInboxItemRoute = WorkerInboxRoute + "/:item"
const WorkerInboxAckRoute = WorkerInboxItemRoute + "/ack"
const WorkerCommandApprovalRoute = "spaces/:space/worker-command-approvals"
const RouterMessageRoute = "spaces/:space/router/messages"

const WorkerMessageRoute = "spaces/:space/workers/:worker/messages"

const SpaceIMRoute = "spaces/:space/im"

const (
	RenameSpaceRoute    = "spaces/:space/rename"
	RenameRouterRoute   = "spaces/:space/router/rename"
	RenameWorkerRoute   = "spaces/:space/workers/:worker/rename"
	DeleteWorkerRoute   = "spaces/:space/workers/:worker/delete"
	WorkerRemovedNotice = "worker_removed"
)

const EnableSpawnAutoApprovalRoute = "spaces/:space/spawn-auto-approval/enable"
const DisableSpawnAutoApprovalRoute = "spaces/:space/spawn-auto-approval/disable"

const MaxMessageImage = 4 << 20

const MessageRoute = "spaces/:space/messages"
const MessageImageRoute = MessageRoute + "/:message/images/:image"

const DeleteSpaceRoute = "spaces/:space/delete"

// CollabInput holds decoded collaboration request fields and their response.
type CollabInput struct {
	Auth, Body, Space, Task, Result Object
	Params                          map[string]string
	Route                           Route
	Secret                          string
	Now, After                      int64
	WorkPage                        string
	WorkLimit                       int
	LogLimit                        int
	ArtifactBytes                   []byte
	MessageImages                   []MessageImage
	MessageImage                    MessageImage
	MessageImagesReferenced         bool
	SpawnVerified                   bool
}

type MessageImage struct {
	Metadata   Object
	Bytes      []byte
	StorageKey string
}

func (c *CollabInput) LogPageLimit() int {
	if c.LogLimit == 0 {
		return -1
	}
	return c.LogLimit
}
