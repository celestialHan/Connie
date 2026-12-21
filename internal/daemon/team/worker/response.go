package worker

import (
	"connie/internal/daemon/model"
	"connie/internal/serverapi"
)

// readInbox handles CLI reads and explicit acknowledgements with the
// credential already bound to the calling session.
func readInbox(space, member string, query model.InboxQuery, send func(method, path string, body any) (object, error)) (*model.InboxResponse, error) {
	return serverapi.DecodeResponse[model.InboxResponse](serverapi.ReadInbox(serverapi.Route("spaces", space, "workers", member, "inbox"), query.Ack, query.Item, query.After, query.AckMore, send))
}
