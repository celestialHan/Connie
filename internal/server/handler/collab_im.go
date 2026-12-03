package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service"
	imservice "connie/internal/server/service/im"
)

// RunIM ties the registered providers to the Server's lifetime.
func (s *Server) RunIM(ctx context.Context) {
	var running sync.WaitGroup
	for _, provider := range s.imProjects {
		running.Go(func() { provider.Run(ctx, s) })
	}
	running.Wait()
}

func (s *Server) IMBindings(ctx context.Context, channel string) ([]model.IMBinding, error) {
	return s.imProjects.Bindings(ctx, s.db, channel)
}

func (s *Server) IMBindingActive(ctx context.Context, b model.IMBinding) (bool, error) {
	return dal.IMBindingActive(ctx, s.db, b)
}

func (s *Server) imCall(ctx context.Context, b model.IMBinding, input *model.CollabInput, use func(request *service.Request, binding model.Object) error) error {
	return s.transact(ctx, func(tx *sql.Tx) error {
		space, binding, err := s.imProjects.AuthorizeBinding(tx, b)
		if err != nil {
			return err
		}
		input.Space = space
		input.Params = map[string]string{"space": b.SpaceID}
		input.Auth = model.Object{"role": "user", "subject": wirejson.Str(space, "owner_id")}
		request := s.newCollabRequest(input)
		request.Begin(tx, s.now().UnixMilli())
		return use(request, binding)
	})
}

// SubmitIMMessage uses the same idempotent user-message operation as PMO.
func (s *Server) SubmitIMMessage(ctx context.Context, b model.IMBinding, raw json.RawMessage) (string, error) {
	if len(raw) > model.MaxEnvelope {
		return "", model.ErrIMMessageRejected
	}
	body, err := dal.CollabObject(raw)
	if err != nil {
		return "", model.ErrIMMessageRejected
	}
	input := &model.CollabInput{Body: body, Route: model.Route{Method: "POST", Path: "spaces/:space/messages", Status: 202}}
	var messageID string
	err = s.imCall(ctx, b, input, func(c *service.Request, binding model.Object) error {
		if !imservice.MessageMatchesBinding(body, binding) {
			return model.ErrIMMessageRejected
		}
		result, err := c.Execute()
		messageID = wirejson.Str(result, "message_id")
		return err
	})
	if errors.Is(err, model.Invalid) || errors.Is(err, model.Conflict) || errors.Is(err, model.TooLarge) {
		return "", model.ErrIMMessageRejected
	}
	return messageID, err
}

func (s *Server) IMReplyLog(ctx context.Context, b model.IMBinding, after int64, limit int) ([]model.IMEvent, error) {
	if after < 0 || limit < 1 || limit > 100 {
		return nil, model.Invalid
	}
	input := &model.CollabInput{After: after, LogLimit: limit}
	var result model.Object
	var request *service.Request
	err := s.imCall(ctx, b, input, func(c *service.Request, binding model.Object) error {
		request = c
		var readErr error
		result, readErr = c.UserLog()
		return readErr
	})
	if err != nil {
		return nil, err
	}
	if err := request.RedactUserResponse(ctx, result); err != nil {
		return nil, err
	}
	var events []model.IMEvent
	err = json.Unmarshal(wirejson.JSONBytes(result["items"]), &events)
	return events, err
}
