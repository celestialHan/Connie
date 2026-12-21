package feishuim

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"time"
	"unicode/utf8"

	"connie/internal/infra/slogx"
	"connie/internal/server/model"
	imservice "connie/internal/server/service/im"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

const (
	logPageSize      = 8
	replyChunkBytes  = 16 * 1024
	replyRetryWindow = 50 * time.Minute
	receivedLifetime = 2 * time.Hour
	backgroundRetry  = 5 * time.Second
)

type collaboration interface {
	submit(ctx context.Context, request json.RawMessage) (string, error)
	log(ctx context.Context, after int64) ([]logEntry, error)
}

type feishuAPI interface {
	chatName(ctx context.Context, chatID string) string
	userName(ctx context.Context, openID string) string
	quoted(ctx context.Context, chatID, messageID string) quote
	reply(ctx context.Context, target origin, text, uuid string) (string, error)
	addReaction(ctx context.Context, messageID, emoji string) (string, error)
	removeReaction(ctx context.Context, messageID, reactionID string) error
}

type bridge struct {
	config  Config
	journal imservice.Journal
	connie  collaboration
	feishu  feishuAPI
	logger  *slog.Logger
	wake    chan struct{}
	active  func(ctx context.Context) (bool, error)
}

func (b *bridge) receive(ctx context.Context, event *larkim.P2MessageReceiveV1) error {
	incoming, allowed := fromEvent(b.config, event)
	if !allowed {
		return nil
	}
	id := digest(b.config.TenantKey, b.config.AppID, incoming.Origin.MessageID)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if active, err := b.isActive(ctx); !active || err != nil {
		return err
	}
	data, err := json.Marshal(incoming)
	if err != nil {
		return err
	}
	inserted, err := b.journal.Accept(ctx, id, data, time.Now())
	if err != nil {
		b.logMessage(slog.LevelError, "im.inbox_failed", incoming.Origin.MessageID, "reason", "journal_unavailable")
		return errors.New("Feishu inbox unavailable")
	}
	if inserted {
		b.logMessage(slog.LevelInfo, "im.message_accepted", incoming.Origin.MessageID)
		select {
		case b.wake <- struct{}{}:
		default:
		}
	}
	return nil
}

func (b *bridge) run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		b.cycle(ctx, time.Now())
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case <-b.wake:
		}
	}
}

func (b *bridge) cycle(ctx context.Context, now time.Time) {
	if active, err := b.isActive(ctx); !active || err != nil {
		return
	}
	report := func(stage string, err error) {
		if err != nil && !errors.Is(err, errPendingSubmission) && ctx.Err() == nil {
			fields := append(failureFields("unavailable", err), "stage", stage, "result", "retry")
			emit(b.logger, slog.LevelWarn, "im.work_retry", fields...)
		}
	}
	report("reaction", b.reactions(ctx, now))
	if err := b.submit(ctx, now); err != nil {
		// Connie may have accepted a POST whose response we did not receive.
		// Recover its original message ID before advancing past any reply to it.
		report("submit", err)
	} else {
		report("read_replies", b.readReplies(ctx))
	}
	report("post_replies", b.postReplies(ctx, now))
}

func (b *bridge) isActive(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if b.active == nil {
		return true, nil
	}
	return b.active(ctx)
}

var errPendingSubmission = errors.New("a Feishu submission is waiting to retry")

func (b *bridge) submit(ctx context.Context, now time.Time) error {
	entries, err := b.journal.PendingSubmissions(ctx)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.RetryAt > now.UnixMilli() {
			return errPendingSubmission
		}
		var incoming message
		if err := json.Unmarshal(e.Incoming, &incoming); err != nil {
			return err
		}
		if _, allowed := b.config.AllowedSenders[incoming.Origin.senderID()]; !allowed {
			if err := b.journal.StopDelivery(ctx, e.ID, "sender_disabled"); err != nil {
				return err
			}
			continue
		}
		if len(e.Request) == 0 {
			b.enrich(ctx, &incoming.Origin)
			e.Request, err = json.Marshal(struct {
				RequestID string `json:"request_id"`
				message
			}{e.ID, incoming})
			if err != nil {
				return err
			}
			if err := b.journal.SaveRequest(ctx, e.ID, []byte(e.Request)); err != nil {
				return err
			}
		}
		connieID, err := b.connie.submit(ctx, e.Request)
		if err != nil {
			if errors.Is(err, model.ErrIMMessageRejected) {
				b.logMessage(slog.LevelWarn, "im.submit_rejected", incoming.Origin.MessageID, "reason", "request_rejected")
				if err := b.journal.StopDelivery(ctx, e.ID, "connie_rejected"); err != nil {
					return err
				}
				continue
			}
			return errors.Join(err, b.journal.RetryDelivery(ctx, e.ID, now.Add(backgroundRetry).UnixMilli()))
		}
		if err := b.journal.MarkSubmitted(ctx, e.ID, connieID); err != nil {
			return err
		}
		b.logMessage(slog.LevelInfo, "im.message_submitted", incoming.Origin.MessageID, slogx.AppendID(nil, "connie_message_id", connieID)...)
	}
	uncertain, err := b.journal.HasPendingSubmission(ctx)
	if err != nil {
		return err
	}
	if uncertain {
		return errPendingSubmission
	}
	return nil
}

func (b *bridge) enrich(ctx context.Context, o *origin) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	o.ChatName = shorten(b.config.ChatName, 160)
	if o.ChatName == "" {
		o.ChatName = b.feishu.chatName(ctx, o.ChatID)
	}
	o.SenderDisplayName = shorten(b.config.AllowedSenders[o.senderID()], 160)
	if o.SenderDisplayName == "" {
		o.SenderDisplayName = b.feishu.userName(ctx, o.senderID())
	}
	if o.ParentID != "" && o.ParentID != o.MessageID && !(o.ThreadID != "" && o.ParentID == o.RootID) {
		reference := b.feishu.quoted(ctx, o.ChatID, o.ParentID)
		o.Quote = &reference
	}
}

func (b *bridge) readReplies(ctx context.Context) error {
	cursor, err := b.journal.Cursor(ctx)
	if err != nil {
		return err
	}
	for page := 0; page < 8; page++ {
		events, err := b.connie.log(ctx, cursor)
		if err != nil {
			return err
		}
		if err := b.journal.QueueReplies(ctx, cursor, events); err != nil {
			return err
		}
		if len(events) < logPageSize {
			break
		}
		cursor = events[len(events)-1].Cursor
	}
	return nil
}

func (b *bridge) postReplies(ctx context.Context, now time.Time) error {
	entries, err := b.journal.PendingReplies(ctx, now.UnixMilli())
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := b.postReply(ctx, now, e); err != nil {
			return err
		}
	}
	return nil
}

func (b *bridge) postReply(ctx context.Context, now time.Time, e model.FeishuEntry) error {
	var incoming message
	if err := json.Unmarshal(e.Incoming, &incoming); err != nil {
		return err
	}
	o := incoming.Origin
	if _, allowed := b.config.AllowedSenders[o.senderID()]; !allowed {
		return b.journal.StopDelivery(ctx, e.ID, "sender_disabled")
	}
	if e.FirstSend == 0 {
		if err := b.journal.MarkSending(ctx, e.ID, now.UnixMilli()); err != nil {
			return err
		}
	} else if now.Sub(time.UnixMilli(e.FirstSend)) >= replyRetryWindow {
		b.logMessage(slog.LevelWarn, "im.reply_unconfirmed", o.MessageID, slogx.AppendID([]any{"reason", "outcome_unknown"}, "reply_id", e.ReplyID)...)
		return b.journal.StopDelivery(ctx, e.ID, "reply_unconfirmed")
	}
	if e.Offset < 0 || e.Offset >= len(e.ReplyText) {
		return errors.New("invalid Feishu reply offset")
	}
	end := min(e.Offset+replyChunkBytes, len(e.ReplyText))
	for end < len(e.ReplyText) && !utf8.RuneStart(e.ReplyText[end]) {
		end--
	}
	uuid := digest(b.config.AppID, o.MessageID, e.ReplyID, strconv.Itoa(e.Offset))[:32]
	if active, err := b.isActive(ctx); !active || err != nil {
		return err
	}
	posted, err := b.feishu.reply(ctx, o, e.ReplyText[e.Offset:end], uuid)
	if err != nil {
		var fault providerError
		rejected := errors.As(err, &fault) && fault.definiteRejection()
		reason := "outcome_unknown"
		if rejected {
			reason = "request_rejected"
		}
		fields := slogx.AppendID(failureFields(reason, err), "reply_id", e.ReplyID)
		b.logMessage(slog.LevelWarn, "im.reply_failed", o.MessageID, fields...)
		if rejected {
			return b.journal.StopDelivery(ctx, e.ID, "feishu_rejected")
		}
		return b.journal.RetryDelivery(ctx, e.ID, now.Add(backgroundRetry).UnixMilli())
	}
	if end == len(e.ReplyText) {
		b.logMessage(slog.LevelInfo, "im.reply_posted", o.MessageID, slogx.AppendID(nil, "reply_message_id", posted)...)
		return b.journal.MarkSent(ctx, e.ID, posted, end)
	}
	return b.journal.AdvanceReply(ctx, e.ID, end)
}

func (b *bridge) reactions(ctx context.Context, now time.Time) error {
	ago := now.Add(-receivedLifetime).UnixMilli()
	entries, err := b.journal.PendingReactions(ctx, now.UnixMilli(), ago, b.config.DisableReactions)
	if err != nil {
		return err
	}
	for _, e := range entries {
		var incoming message
		if err := json.Unmarshal(e.Incoming, &incoming); err != nil {
			return err
		}
		call, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		err := b.updateReaction(ctx, call, now, e, incoming.Origin)
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

func (b *bridge) updateReaction(ctx, call context.Context, now time.Time, e model.FeishuEntry, o origin) error {
	if active, err := b.isActive(call); !active || err != nil {
		return err
	}
	deferRetry := func(err error) error {
		b.logMessage(slog.LevelWarn, "im.reaction_failed", o.MessageID, failureFields("unavailable", err)...)
		return b.journal.RetryReaction(ctx, e.ID, now.Add(30*time.Second).UnixMilli())
	}
	_, allowed := b.config.AllowedSenders[o.senderID()]
	clear := e.StopReason != "" || !allowed || b.config.DisableReactions || now.Sub(time.UnixMilli(e.AcceptedAt)) >= receivedLifetime
	if e.ReceivedReaction != "" && (e.SentID != "" || clear) {
		if err := b.feishu.removeReaction(call, o.MessageID, e.ReceivedReaction); err != nil {
			return deferRetry(err)
		}
		if err := b.journal.ClearReaction(ctx, e.ID); err != nil {
			return err
		}
		if active, err := b.isActive(call); !active || err != nil {
			return err
		}
	}
	if e.SentID != "" && !e.DoneReaction && allowed && !b.config.DisableReactions {
		if _, err := b.feishu.addReaction(call, o.MessageID, "DONE"); err != nil {
			return deferRetry(err)
		}
		return b.journal.MarkReacted(ctx, e.ID)
	}
	if !clear && e.SentID == "" && e.ReceivedReaction == "" {
		id, err := b.feishu.addReaction(call, o.MessageID, "GoGoGo")
		if err != nil {
			return deferRetry(err)
		}
		return b.journal.SaveReaction(ctx, e.ID, id)
	}
	if !allowed {
		return b.journal.RetryReaction(ctx, e.ID, now.Add(receivedLifetime).UnixMilli())
	}
	return nil
}

type logEntry = model.IMEvent
