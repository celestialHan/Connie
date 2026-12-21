package im

import (
	"context"
	"net/http"

	"connie/internal/server/model"
	"connie/internal/server/service/im"
)

type Transport interface {
	ReadJSONBody(r *http.Request) ([]byte, error)
	LogResult(operation string, link model.LogLink, err error)
	WithTrace(ctx context.Context, trace *model.RequestTrace) context.Context
}

type Handler struct {
	HTTP    Transport
	Service im.Service
}

// Verify reads a single delivery. The caller must select appID from
// trusted route configuration, never from request JSON. A successful signed
// delivery consumes its nonce durably. This method does not enqueue work or
// apply a confirmation. A business handler would still need its own atomic
// task/decision checks and event deduplication.
func (s Handler) Verify(appID string, r *http.Request) (out model.FeishuDelivery, verifyErr error) {
	var link model.LogLink
	defer func() {
		s.HTTP.LogResult("feishu", link, verifyErr)
		if classified, ok := verifyErr.(model.ClassifiedFailure); ok {
			verifyErr = classified.Err
		}
	}()
	app, ok := s.Service.App(appID)
	if !ok {
		return model.FeishuDelivery{}, model.NotFound
	}
	if r.Method != http.MethodPost {
		return model.FeishuDelivery{}, model.WrongMethod
	}
	raw, err := s.HTTP.ReadJSONBody(r)
	if err != nil {
		return model.FeishuDelivery{}, err
	}

	return s.Service.Verify(r.Context(), appID, app, signingHeaders(r.Header), raw, func(delivery model.FeishuDelivery) context.Context {
		link.Message = delivery.MessageID
		if c := delivery.Confirmation; c != nil {
			link.Task = c.TaskID
			link.SetTarget(c.Target)
		}
		return s.HTTP.WithTrace(r.Context(), &model.RequestTrace{Link: link})
	})
}

func signingHeaders(headers http.Header) im.Signature {
	return im.Signature{
		Timestamp: headers.Values("X-Lark-Request-Timestamp"),
		Nonce:     headers.Values("X-Lark-Request-Nonce"),
		Digest:    headers.Values("X-Lark-Signature"),
	}
}
