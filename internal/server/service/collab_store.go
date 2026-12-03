package service

import (
	"connie/internal/server/dal"
	"connie/internal/server/model"
)

func (c *Request) Event(stream, kind, space string, seq int64, data model.Object) (model.Object, error) {
	return dal.AppendEvent(c.Tx, stream, kind, space, seq, data)
}
