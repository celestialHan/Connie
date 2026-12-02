package httpx

import (
	"context"
	"errors"
	"log/slog"

	"connie/internal/pkg/slogx"
	"connie/internal/pkg/wirejson"
	"connie/internal/server/model"
)

type Link struct {
	Task, Message, Executor, Agent, Thread, Turn string
	Seq                                          int64
}

func (l *Link) Envelope(e model.Envelope) {
	p := e.Payload
	l.Task, l.Message = wirejson.Str(p, "task_id"), e.MessageID
	l.SetTarget(wirejson.Obj(p, "target"))
	if thread := wirejson.Str(p, "threadId"); thread != "" {
		l.Thread = thread
	}
	l.Turn = wirejson.Str(p, "turnId")
	if wirejson.Has(p, "event_seq") {
		l.Seq = wirejson.Num(p, "event_seq")
	}
}

func (l *Link) SetTarget(target model.Object) {
	if target != nil {
		l.Executor, l.Agent = wirejson.Str(target, "executor_id"), wirejson.Str(target, "agent_id")
		l.Thread = wirejson.Str(target, "threadId")
	}
}

// FillTask adds durable linkage while preserving identifiers from the current Envelope.
func (l *Link) FillTask(target model.Object, thread, turn string, seq int64) {
	l.Executor, l.Agent = wirejson.Str(target, "executor_id"), wirejson.Str(target, "agent_id")
	if l.Thread == "" {
		l.Thread = thread
		if l.Thread == "" {
			l.Thread = wirejson.Str(target, "threadId")
		}
	}
	if l.Turn == "" {
		l.Turn = turn
	}
	if l.Seq == 0 {
		l.Seq = seq
	}
}

func Log(logger *slog.Logger, level slog.Level, event string, l Link, fields ...any) {
	if logger == nil {
		return
	}
	for _, field := range []struct{ key, value string }{
		{"task_id", l.Task}, {"message_id", l.Message}, {"executor_id", l.Executor},
		{"agent_id", l.Agent}, {"threadId", l.Thread}, {"turnId", l.Turn},
	} {
		fields = slogx.AppendID(fields, field.key, field.value)
	}
	if l.Seq > 0 && l.Seq <= model.MaxSafe {
		fields = append(fields, "event_seq", l.Seq)
	}
	slogx.Emit(logger, level, "server", event, fields...)
}

type Trace struct {
	Operation string
	State     string
	Link      Link
}

type traceKey struct{}

func RequestLink(ctx context.Context) Link {
	if trace, ok := ctx.Value(traceKey{}).(*Trace); ok {
		return trace.Link
	}
	return Link{}
}

func WithTrace(ctx context.Context, trace *Trace) context.Context {
	return context.WithValue(ctx, traceKey{}, trace)
}
func LogFailure(err error) (slog.Level, string, int) {
	reason := "internal_error"
	var classified model.ClassifiedFailure
	if errors.As(err, &classified) {
		reason = classified.Reason
	}
	for _, known := range []*model.ResponseError{model.Invalid, model.InvalidDisplayName, model.UnsupportedVersion, model.Unauthorized, model.Forbidden,
		model.NotFound, model.WrongMethod, model.HashConflict, model.Conflict, model.NotReady, model.Expired, model.TooLarge,
		model.UnsupportedMedia, model.InvalidHash, model.Unavailable} {
		if errors.Is(err, known) {
			if reason == "internal_error" {
				reason = known.Code
				if known == model.Forbidden {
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
