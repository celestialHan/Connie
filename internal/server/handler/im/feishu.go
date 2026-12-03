package im

import (
	"context"
	"io"
	"log/slog"
	"net/http"

	"connie/internal/server/httpx"
	"connie/internal/server/model"
	"connie/internal/server/service/im"
)

type Verifier interface {
	App(id string) (model.FeishuApp, bool)
	Verify(ctx context.Context, appID string, app model.FeishuApp, headers im.Signature, raw []byte, trace func(delivery model.FeishuDelivery) context.Context) (model.FeishuDelivery, error)
}

type Handler struct {
	Service Verifier
	Logger  *slog.Logger
}

// VerifyFeishu reads a single delivery. The caller must select appID from
// trusted route configuration, never from request JSON. A successful signed
// delivery consumes its nonce durably. This method does not enqueue work or
// apply a confirmation. A business handler would still need its own atomic
// task/decision checks and event deduplication.
func (s Handler) Verify(appID string, r *http.Request) (out model.FeishuDelivery, verifyErr error) {
	var link httpx.Link
	defer func() {
		if verifyErr != nil {
			level, reason, status := httpx.LogFailure(verifyErr)
			httpx.Log(s.Logger, level, "feishu.rejected", link, "reason", reason, "http_status", status)
			if classified, ok := verifyErr.(model.ClassifiedFailure); ok {
				verifyErr = classified.Err
			}
		} else {
			httpx.Log(s.Logger, slog.LevelInfo, "feishu.accepted", link)
		}
	}()
	app, ok := s.Service.App(appID)
	if !ok {
		return model.FeishuDelivery{}, model.NotFound
	}
	if r.Method != http.MethodPost {
		return model.FeishuDelivery{}, model.WrongMethod
	}
	if !httpx.ContentType(r, "application/json") || !httpx.IdentityEncoding(r) {
		return model.FeishuDelivery{}, model.UnsupportedMedia
	}
	if r.ContentLength > model.MaxEnvelope {
		return model.FeishuDelivery{}, model.TooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, model.MaxEnvelope+1))
	if err != nil {
		return model.FeishuDelivery{}, model.Invalid
	}
	if len(raw) > model.MaxEnvelope {
		return model.FeishuDelivery{}, model.TooLarge
	}

	return s.Service.Verify(r.Context(), appID, app, signingHeaders(r.Header), raw, func(delivery model.FeishuDelivery) context.Context {
		link.Message = delivery.MessageID
		if c := delivery.Confirmation; c != nil {
			link.Task = c.TaskID
			link.SetTarget(c.Target)
		}
		return httpx.WithTrace(r.Context(), &httpx.Trace{Link: link})
	})
}

func signingHeaders(headers http.Header) im.Signature {
	return im.Signature{
		Timestamp: headers.Values("X-Lark-Request-Timestamp"),
		Nonce:     headers.Values("X-Lark-Request-Nonce"),
		Digest:    headers.Values("X-Lark-Signature"),
	}
}
