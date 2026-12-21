package coordination

import (
	"context"
	"encoding/json"
	"errors"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/model"
)

func (s *coordinator) withBinding(ctx context.Context, b model.IMBinding, input *model.CollabInput, use func(request *request, binding model.Object) error) error {
	return s.withRequest(ctx, input, func(request *request) error {
		space, binding, err := s.deps.Projects.AuthorizeBinding(request.Tx, b)
		if err != nil {
			return err
		}
		input.Space = space
		input.Params = map[string]string{"space": b.SpaceID}
		input.Auth = model.Object{"role": "user", "subject": jsonx.Str(space, "owner_id")}
		return use(request, binding)
	})
}

// SubmitIMMessage uses the same idempotent user-message operation as PMO.
func (s *coordinator) SubmitIMMessage(ctx context.Context, b model.IMBinding, raw json.RawMessage) (string, error) {
	if len(raw) > model.MaxEnvelope {
		return "", model.ErrIMMessageRejected
	}
	decoded, err := protocol.DecodeJSON(raw)
	body, ok := decoded.(model.Object)
	if err != nil || !ok {
		return "", model.ErrIMMessageRejected
	}
	input := &model.CollabInput{Body: body, Route: model.Route{Method: "POST", Path: "spaces/:space/messages", Status: 202}}
	var messageID string
	err = s.withBinding(ctx, b, input, func(c *request, binding model.Object) error {
		if !s.deps.Projects.MessageMatchesBinding(body, binding) {
			return model.ErrIMMessageRejected
		}
		result, err := c.execute(Request.UserMessage)
		messageID = jsonx.Str(result, "message_id")
		return err
	})
	if errors.Is(err, model.Invalid) || errors.Is(err, model.Conflict) || errors.Is(err, model.TooLarge) {
		return "", model.ErrIMMessageRejected
	}
	return messageID, err
}

func (s *coordinator) IMReplyLog(ctx context.Context, b model.IMBinding, after int64, limit int) ([]model.IMEvent, error) {
	if after < 0 || limit < 1 || limit > 100 {
		return nil, model.Invalid
	}
	input := &model.CollabInput{After: after, LogLimit: limit}
	var result model.Object
	var handled *request
	err := s.withBinding(ctx, b, input, func(c *request, binding model.Object) error {
		handled = c
		var readErr error
		result, readErr = c.UserLog()
		return readErr
	})
	if err != nil {
		return nil, err
	}
	if err := handled.redactUserResponse(ctx, result); err != nil {
		return nil, err
	}
	var events []model.IMEvent
	err = json.Unmarshal(protocol.JSONBytes(result["items"]), &events)
	return events, err
}
