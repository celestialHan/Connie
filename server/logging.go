package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"unicode/utf8"
)

// NewJSONLogger returns the default server logger.
func NewJSONLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stderr, nil))
}

type logLink struct {
	task, message, executor, agent, thread, turn string
	seq                                          int64
}

func (l *logLink) envelope(e Envelope) {
	p := e.Payload
	l.task, l.message = str(p, "task_id"), e.MessageID
	l.target(obj(p, "target"))
	if thread := str(p, "threadId"); thread != "" {
		l.thread = thread
	}
	l.turn = str(p, "turnId")
	if has(p, "event_seq") {
		l.seq = num(p, "event_seq")
	}
}

func (l *logLink) target(target Object) {
	if target != nil {
		l.executor, l.agent = str(target, "executor_id"), str(target, "agent_id")
		l.thread = str(target, "threadId")
	}
}

// fillTask adds durable linkage while preserving identifiers from the current envelope.
func (l *logLink) fillTask(t *task) {
	target := t.target()
	l.executor, l.agent = str(target, "executor_id"), str(target, "agent_id")
	if l.thread == "" {
		l.thread = t.Thread
		if l.thread == "" {
			l.thread = str(target, "threadId")
		}
	}
	if l.turn == "" {
		l.turn = t.Turn
	}
	if l.seq == 0 {
		l.seq = t.View.LastEventSeq
	}
}

func (s *Server) log(level slog.Level, event string, l logLink, fields ...any) {
	if s.logger == nil {
		return
	}
	for _, field := range []struct{ key, value string }{
		{"task_id", l.task}, {"message_id", l.message}, {"executor_id", l.executor},
		{"agent_id", l.agent}, {"threadId", l.thread}, {"turnId", l.turn},
	} {
		if len(field.value) > 0 && len(field.value) <= 1024 && utf8.ValidString(field.value) {
			digest := sha256.Sum256([]byte(field.value))
			fields = append(fields, field.key+"_hash", "sha256:"+hex.EncodeToString(digest[:]))
		}
	}
	if l.seq > 0 && l.seq <= maxSafe {
		fields = append(fields, "event_seq", l.seq)
	}
	fields = append(fields, "component", "server", "event", event)
	s.logger.Log(context.Background(), level, event, fields...)
}

// Classified failures retain the existing wire error and carry a fixed log reason.
type classifiedFailure struct {
	error
	reason string
}

func (f classifiedFailure) Unwrap() error { return f.error }

func logFailure(err error) (slog.Level, string, int) {
	reason := "internal_error"
	var classified classifiedFailure
	if errors.As(err, &classified) {
		reason = classified.reason
	}
	for _, known := range []*responseError{invalid, unsupportedVersion, unauthorized, forbidden,
		notFound, wrongMethod, hashConflict, conflict, notReady, expired, tooLarge,
		unsupportedMedia, invalidHash, unavailable} {
		if errors.Is(err, known) {
			if reason == "internal_error" {
				reason = known.Code
				if known == forbidden {
					reason = "outside_scope"
				}
			}
			if known.Status >= 500 {
				return slog.LevelError, reason, known.Status
			}
			return slog.LevelWarn, reason, known.Status
		}
	}
	return slog.LevelError, reason, 503
}

type requestLog struct {
	operation string
	state     string
	link      logLink
}

type requestLogKey struct{}

func requestLink(ctx context.Context) logLink {
	if trace, ok := ctx.Value(requestLogKey{}).(*requestLog); ok {
		return trace.link
	}
	return logLink{}
}
