// Package log provides structured events and managed diagnostic logs.
package slogx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"unicode/utf8"
)

// NewJSONLogger writes JSON lines to w, or to stderr when w is nil.
func NewJSONLogger(w io.Writer) *slog.Logger {
	if w == nil {
		w = os.Stderr
	}
	return slog.New(slog.NewJSONHandler(w, nil))
}

// AppendID appends a hashed identifier field for a valid, nonempty UTF-8 ID.
func AppendID(fields []any, key, id string) []any {
	if len(id) == 0 || len(id) > 1024 || !utf8.ValidString(id) {
		return fields
	}
	digest := sha256.Sum256([]byte(id))
	return append(fields, key+"_hash", "sha256:"+hex.EncodeToString(digest[:]))
}

// Emit records an event at level with its stable component and event fields.
func Emit(logger *slog.Logger, level slog.Level, component, event string, fields ...any) {
	fields = append(fields, "component", component, "event", event)
	logger.Log(context.Background(), level, event, fields...)
}
