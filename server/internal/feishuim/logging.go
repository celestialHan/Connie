package feishuim

import (
	"errors"
	"log/slog"

	"connie/server/internal/daemon"
	"connie/server/pkg/log"
)

func (b *bridge) logMessage(level slog.Level, event, messageID string, fields ...any) {
	log.Emit(b.logger, level, "feishu", event, log.AppendID(fields, "message_id", messageID)...)
}

func failureFields(reason string, err error) []any {
	var status int
	var serverErr *daemon.HTTPError
	var feishuErr providerError
	switch {
	case errors.As(err, &serverErr):
		status = serverErr.Status
	case errors.As(err, &feishuErr):
		status = feishuErr.status
		if feishuErr.rateLimited() {
			reason = "rate_limited"
		}
	}
	fields := []any{"reason", reason}
	if status >= 100 && status <= 599 {
		fields = append(fields, "http_status", status)
	}
	return fields
}
