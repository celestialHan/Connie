package coordination

import (
	"context"
	"log/slog"
	"os"

	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/im"
)

// coordinator shares one transaction boundary across HTTP, IM and Daemon requests.
type coordinator struct {
	deps   Dependencies
	store  *dal.Store
	epoch  string
	feishu im.Service
}

func (s *coordinator) Close() error { return s.store.DB.Close() }

func (s *coordinator) Epoch() string { return s.epoch }

func (s *coordinator) CheckHealth(ctx context.Context) error {
	return s.store.CheckHealth(ctx)
}

func (s *coordinator) IMBindings(ctx context.Context, channel string) ([]model.IMBinding, error) {
	return s.deps.Projects.Bindings(ctx, s.store, channel)
}

func (s *coordinator) IMBindingActive(ctx context.Context, b model.IMBinding) (bool, error) {
	return dal.IMBindingActive(ctx, s.store.DB, b)
}

func (s *coordinator) Feishu() im.Service { return s.feishu }

func (s *coordinator) transact(ctx context.Context, fn func(tx *dal.Transaction) error) error {
	return dal.TransactEvents(ctx, s.store.DB, fn, s.deps.Push.Wake, func(stage string) {
		s.deps.Log(ctx, slog.LevelError, "sqlite.transaction_failed", "reason", stage)
	})
}

func (s *coordinator) newRequest(input *model.CollabInput) *request {
	req := newRequest(input, s.deps.Registry, s.epoch, s.deps.Push.Activity, s.store.DB)
	req.IMProjects = s.deps.Projects
	return req
}

// PrepareConnection resolves the bootstrap credential without opening a transaction.
func (s *coordinator) PrepareConnection(input *model.CollabInput) {
	input.Now = s.deps.Now().UnixMilli()
	input.Auth = s.deps.Registry[policy.CollabDigest([]byte(input.Secret))]
}

func (s *coordinator) withRequest(ctx context.Context, input *model.CollabInput, apply func(req *request) error) error {
	req := s.newRequest(input)
	return s.transact(ctx, func(tx *dal.Transaction) error {
		req.Tx, req.Now = tx, s.deps.Now().UnixMilli()
		return apply(req)
	})
}

func (s *coordinator) OpenMessageImage(image model.MessageImage) (*os.File, error) {
	return s.store.Attachments.OpenVerified(image)
}

func (c *request) Event(stream, kind, space string, seq int64, data model.Object) (model.Object, error) {
	return dal.AppendEvent(c.Tx, stream, kind, space, seq, data)
}

func (s *coordinator) HandleRequest(ctx context.Context, input *model.CollabInput, action Action) (stage string, err error) {
	keepImages := false
	if action.DecodeErr == nil && len(input.MessageImages) != 0 {
		defer func() {
			if !keepImages {
				s.removeStagedImages(ctx, input.MessageImages)
			}
		}()
		if err := s.stageImages(input.MessageImages); err != nil {
			return "stage_images", err
		}
	}

	stage = "authenticate"
	var rejection error
	var handled *request
	err = s.withRequest(ctx, input, func(req *request) error {
		handled = req
		var authErr error
		stage, authErr = req.authorizeAction(action)
		if authErr != nil {
			return authErr
		}
		if action.AuthorizeOnly {
			return nil
		}
		result, err := req.execute(action.Operation)
		if err == model.Expired {
			// Commit the expiration before reporting the rejection.
			rejection = err
			return nil
		}
		if err != nil {
			return err
		}
		req.Result = result
		if err := req.RefreshWorkerPresence(); err != nil {
			return err
		}
		if req.MessageImagesReferenced {
			if err := ctx.Err(); err != nil {
				return err
			}
			keepImages = true
		}
		return nil
	})
	if err != nil {
		// An uncertain commit may have persisted the image references.
		if dal.TransactionAborted(err) {
			keepImages = false
		}
		return stage, err
	}
	if rejection != nil {
		return stage, rejection
	}
	if !action.AuthorizeOnly && input.Result != nil && input.Auth["role"] == "user" {
		// Redaction reads issued tokens through the pool after releasing the transaction.
		err = handled.redactUserResponse(ctx, input.Result)
	}
	return stage, err
}

func (s *coordinator) stageImages(images []model.MessageImage) error {
	for i := range images {
		image := &images[i]
		key, err := s.store.Attachments.Stage(*image)
		if err != nil {
			return err
		}
		image.StorageKey, image.Bytes = key, nil
	}
	return nil
}

func (s *coordinator) removeStagedImages(ctx context.Context, images []model.MessageImage) {
	for _, image := range images {
		if image.StorageKey == "" {
			continue
		}
		if err := s.store.Attachments.Remove(image.StorageKey); err != nil {
			s.deps.Log(ctx, slog.LevelError, "message_attachment.cleanup_failed")
		}
	}
}

// ReadEvents rechecks the credential and scope before delivery. Socket writes follow commit.
func (s *coordinator) ReadEvents(ctx context.Context, daemon, secret string, after int64) (model.Object, error) {
	input := &model.CollabInput{Secret: secret, Params: map[string]string{"daemon": daemon}, After: after}
	var batch model.Object
	err := s.withRequest(ctx, input, func(req *request) error {
		if err := req.Authenticate(); err != nil {
			return err
		}
		if input.Auth["role"] != "daemon" {
			return model.Forbidden
		}
		if err := req.authorizePath(); err != nil {
			return err
		}
		var err error
		batch, err = req.PushEvents()
		return err
	})
	return batch, err
}
