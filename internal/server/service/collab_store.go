package service

import (
	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
)

func (c *Request) Event(stream, kind, space string, seq int64, data model.Object) (model.Object, error) {
	out, inserted, err := dal.AppendEvent(c.Tx, stream, kind, space, seq, data)
	// WorkCandidates reads these routed events. Cooperative inbox items,
	// receipts and conversation history do not become Daemon work.
	if inserted && wirejson.Str(data, "work_id") != "" && !wirejson.Has(data, "cooperative_worker_id") {
		c.MarkWorkAvailable(wirejson.Str(data, "daemon_id"))
	}
	return out, err
}
