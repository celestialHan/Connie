package handler

import (
	"connie/internal/server/model"
)

var (
	invalid          = model.Invalid
	forbidden        = model.Forbidden
	notFound         = model.NotFound
	conflict         = model.Conflict
	notReady         = model.NotReady
	expired          = model.Expired
	tooLarge         = model.TooLarge
	unsupportedMedia = model.UnsupportedMedia
)
