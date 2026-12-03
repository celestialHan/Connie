package handler

import (
	"net/http"

	"connie/internal/server/model"
)

type FeishuApp = model.FeishuApp
type FeishuDelivery = model.FeishuDelivery
type FeishuConfirmationBinding = model.FeishuConfirmationBinding
type FeishuConfirmationResolver = model.FeishuConfirmationResolver

// VerifyFeishu exposes the existing embedded callback entrypoint.
func (s *Server) VerifyFeishu(appID string, r *http.Request) (model.FeishuDelivery, error) {
	return s.feishu.Verify(appID, r)
}
