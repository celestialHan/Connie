package feishuim

import (
	"errors"
	"log/slog"

	"connie/internal/infra/slogx"
)

func emit(logger *slog.Logger, level slog.Level, event string, fields ...any) {
	slogx.Emit(logger, level, "server", event, append(fields, "provider", providerID)...)
}

func (b *bridge) logMessage(level slog.Level, event, messageID string, fields ...any) {
	emit(b.logger, level, event, slogx.AppendID(fields, "message_id", messageID)...)
}

func failureFields(reason string, err error) []any {
	var status int
	var feishuErr providerError
	if errors.As(err, &feishuErr) {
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
