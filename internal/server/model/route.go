package model

type Route struct {
	Method, Path, Roles string
	Status              int
}

const WorkbenchRoutePrefix = "workbench/"

const CooperativeMembershipRoute = "spaces/:space/cooperative-membership"
const RouterInboxRoute = "spaces/:space/inbox"
const RouterInboxItemRoute = RouterInboxRoute + "/:item"
const RouterInboxAckRoute = RouterInboxItemRoute + "/ack"
const RouterReplyRoute = "spaces/:space/messages/:item/replies"
const WorkerInboxRoute = "spaces/:space/workers/:worker/inbox"
const WorkerInboxItemRoute = WorkerInboxRoute + "/:item"
const WorkerInboxAckRoute = WorkerInboxItemRoute + "/ack"
const UserMessageRoute = "spaces/:space/user/messages"
const RouterMessageRoute = "spaces/:space/router/messages"

const WorkerReplyRoute = WorkerMessageRoute + "/:item/replies"
const WorkerMessageRoute = "spaces/:space/workers/:worker/messages"

const (
	RenameSpaceRoute    = "spaces/:space/rename"
	RenameRouterRoute   = "spaces/:space/router/rename"
	WorkerJoinedNotice  = "worker_joined"
	WorkerRemovedNotice = "worker_removed"
)

const MaxMessageImage = 4 << 20

const MessageRoute = "spaces/:space/messages"
const MessageImageRoute = MessageRoute + "/:message/images/:image"

const DeleteSpaceRoute = "spaces/:space/delete"

// CollabInput holds decoded collaboration request fields and their response.
type CollabInput struct {
	Trace                           RequestTrace `json:"-"`
	Auth, Body, Space, Task, Result Object
	Params                          map[string]string
	Route                           Route
	Secret                          string
	Now, After                      int64
	InboxView                       string
	EventPage                       string
	EventLimit                      int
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
