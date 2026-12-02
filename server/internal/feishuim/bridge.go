package feishuim

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"time"
	"unicode/utf8"

	"connie/server/internal/daemon"
	"connie/server/pkg/log"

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
	submit(context.Context, json.RawMessage) (string, error)
	log(context.Context, int64) ([]logEntry, error)
}

type feishuAPI interface {
	chatName(context.Context, string) string
	userName(context.Context, string) string
	quoted(context.Context, string, string) quote
	reply(context.Context, origin, string, string) (string, error)
	addReaction(context.Context, string, string) (string, error)
	removeReaction(context.Context, string, string) error
}

type bridge struct {
	config  Config
	journal *journal
	connie  collaboration
	feishu  feishuAPI
	logger  *slog.Logger
	wake    chan struct{}
	active  func(context.Context) (bool, error)
}

// Run attaches the Feishu channel to an existing local Connie Server. The
// caller holds the channel lock through startup, processing, and shutdown.
func Run(ctx context.Context, cfg Config, home, origin, token, appSecret string, logger *slog.Logger) error {
	fail := func(reason string, err error) error {
		log.Emit(logger, slog.LevelError, "feishu", "feishu.start_failed", failureFields(reason, err)...)
		return errors.New("Feishu startup failed")
	}
	if err := cfg.validate(); err != nil {
		return fail("config_invalid", err)
	}
	if token == "" {
		return fail("user_credential_unavailable", nil)
	}
	if appSecret == "" {
		return fail("app_secret_unavailable", nil)
	}
	client, err := daemon.NewHTTP(origin)
	if err != nil {
		return fail("config_invalid", err)
	}
	if _, err := client.Request(ctx, http.MethodGet, daemon.Route("spaces", cfg.SpaceID), token, nil, 4<<20); err != nil {
		return fail("space_unavailable", err)
	}
	store, err := openJournal(filepath.Join(home, "data", "feishu-im.db"), cfg.bindingKey())
	if err != nil {
		return fail("journal_unavailable", err)
	}
	defer store.db.Close()
	b := &bridge{config: cfg, journal: store, connie: &connieClient{client, token, cfg.SpaceID}, logger: logger, wake: make(chan struct{}, 1)}
	api, ws := newFeishuClient(cfg, appSecret, logger, b.receive)
	b.feishu = api
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.run(ctx)
	}()
	// SDK errors may contain endpoint details or credentials.
	_ = ws.Start(ctx)
	wasActive := ctx.Err() == nil
	cancel()
	<-done
	if wasActive {
		log.Emit(logger, slog.LevelError, "feishu", "feishu.websocket_stopped", "reason", "connection_lost")
		return errors.New("Feishu WebSocket stopped")
	}
	log.Emit(logger, slog.LevelInfo, "feishu", "feishu.stopped")
	return nil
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
	inserted, err := b.journal.accept(ctx, id, incoming, time.Now())
	if err != nil {
		b.logMessage(slog.LevelError, "feishu.inbox_failed", incoming.Origin.MessageID, "reason", "journal_unavailable")
		return errors.New("Feishu inbox unavailable")
	}
	if inserted {
		b.logMessage(slog.LevelInfo, "feishu.message_accepted", incoming.Origin.MessageID)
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
			log.Emit(b.logger, slog.LevelWarn, "feishu", "feishu.work_retry", fields...)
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
	entries, err := b.journal.selectEntries(ctx, `connie_id='' AND stop_reason=''`)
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
		if _, allowed := b.config.AllowedSenders[incoming.Origin.SenderOpenID]; !allowed {
			if err := b.journal.update(ctx, e.ID, `stop_reason='sender_disabled',reaction_retry_at=0`); err != nil {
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
			if err := b.journal.update(ctx, e.ID, `request=?`, []byte(e.Request)); err != nil {
				return err
			}
		}
		connieID, err := b.connie.submit(ctx, e.Request)
		if err != nil {
			var fault *daemon.HTTPError
			if errors.As(err, &fault) && (fault.Status == http.StatusBadRequest || fault.Status == http.StatusConflict || fault.Status == http.StatusRequestEntityTooLarge) {
				b.logMessage(slog.LevelWarn, "feishu.submit_rejected", incoming.Origin.MessageID, failureFields("request_rejected", err)...)
				if err := b.journal.update(ctx, e.ID, `stop_reason='connie_rejected',reaction_retry_at=0`); err != nil {
					return err
				}
				continue
			}
			delay := backgroundRetry
			if fault != nil {
				delay = max(delay, fault.RetryAfter)
			}
			return errors.Join(err, b.journal.update(ctx, e.ID, `retry_at=?`, now.Add(delay).UnixMilli()))
		}
		if err := b.journal.update(ctx, e.ID, `connie_id=?,retry_at=0`, connieID); err != nil {
			return err
		}
		b.logMessage(slog.LevelInfo, "feishu.message_submitted", incoming.Origin.MessageID, log.AppendID(nil, "connie_message_id", connieID)...)
	}
	var uncertain bool
	if err := b.journal.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM feishu_message
 WHERE binding=? AND connie_id='' AND stop_reason='' AND length(request)>0)`, b.journal.binding).Scan(&uncertain); err != nil {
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
	o.SenderDisplayName = shorten(b.config.AllowedSenders[o.SenderOpenID], 160)
	if o.SenderDisplayName == "" {
		o.SenderDisplayName = b.feishu.userName(ctx, o.SenderOpenID)
	}
	if o.ParentID != "" && o.ParentID != o.MessageID && !(o.ThreadID != "" && o.ParentID == o.RootID) {
		reference := b.feishu.quoted(ctx, o.ChatID, o.ParentID)
		o.Quote = &reference
	}
}

func (b *bridge) readReplies(ctx context.Context) error {
	cursor, err := b.journal.cursor(ctx)
	if err != nil {
		return err
	}
	for page := 0; page < 8; page++ {
		events, err := b.connie.log(ctx, cursor)
		if err != nil {
			return err
		}
		if err := b.journal.queueReplies(ctx, cursor, events); err != nil {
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
	entries, err := b.journal.selectEntries(ctx, `reply_id!='' AND sent_id='' AND stop_reason='' AND retry_at<=?`, now.UnixMilli())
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

func (b *bridge) postReply(ctx context.Context, now time.Time, e entry) error {
	var incoming message
	if err := json.Unmarshal(e.Incoming, &incoming); err != nil {
		return err
	}
	o := incoming.Origin
	if _, allowed := b.config.AllowedSenders[o.SenderOpenID]; !allowed {
		return b.journal.update(ctx, e.ID, `stop_reason='sender_disabled',reaction_retry_at=0`)
	}
	if e.FirstSend == 0 {
		if err := b.journal.update(ctx, e.ID, `first_send=?`, now.UnixMilli()); err != nil {
			return err
		}
	} else if now.Sub(time.UnixMilli(e.FirstSend)) >= replyRetryWindow {
		b.logMessage(slog.LevelWarn, "feishu.reply_unconfirmed", o.MessageID, log.AppendID([]any{"reason", "outcome_unknown"}, "reply_id", e.ReplyID)...)
		return b.journal.update(ctx, e.ID, `stop_reason='reply_unconfirmed',reaction_retry_at=0`)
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
		fields := log.AppendID(failureFields(reason, err), "reply_id", e.ReplyID)
		b.logMessage(slog.LevelWarn, "feishu.reply_failed", o.MessageID, fields...)
		if rejected {
			return b.journal.update(ctx, e.ID, `stop_reason='feishu_rejected',reaction_retry_at=0`)
		}
		return b.journal.update(ctx, e.ID, `retry_at=?`, now.Add(backgroundRetry).UnixMilli())
	}
	if end == len(e.ReplyText) {
		b.logMessage(slog.LevelInfo, "feishu.reply_posted", o.MessageID, log.AppendID(nil, "reply_message_id", posted)...)
		return b.journal.update(ctx, e.ID, `sent_id=?,reply_offset=?,retry_at=0,reaction_retry_at=0`, posted, end)
	}
	return b.journal.update(ctx, e.ID, `reply_offset=?,first_send=0,retry_at=0`, end)
}

func (b *bridge) reactions(ctx context.Context, now time.Time) error {
	ago := now.Add(-receivedLifetime).UnixMilli()
	entries, err := b.journal.selectEntries(ctx, `reaction_retry_at<=? AND (
 (? AND sent_id!='' AND done_reaction=0) OR
 (received_reaction!='' AND (sent_id!='' OR stop_reason!='' OR accepted_at<=? OR ?)) OR
 (? AND sent_id='' AND stop_reason='' AND received_reaction='' AND accepted_at>?))`,
		now.UnixMilli(), !b.config.DisableReactions, ago, b.config.DisableReactions, !b.config.DisableReactions, ago)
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

func (b *bridge) updateReaction(ctx, call context.Context, now time.Time, e entry, o origin) error {
	if active, err := b.isActive(call); !active || err != nil {
		return err
	}
	deferRetry := func(err error) error {
		b.logMessage(slog.LevelWarn, "feishu.reaction_failed", o.MessageID, failureFields("unavailable", err)...)
		return b.journal.update(ctx, e.ID, `reaction_retry_at=?`, now.Add(30*time.Second).UnixMilli())
	}
	_, allowed := b.config.AllowedSenders[o.SenderOpenID]
	clear := e.StopReason != "" || !allowed || b.config.DisableReactions || now.Sub(time.UnixMilli(e.AcceptedAt)) >= receivedLifetime
	if e.ReceivedReaction != "" && (e.SentID != "" || clear) {
		if err := b.feishu.removeReaction(call, o.MessageID, e.ReceivedReaction); err != nil {
			return deferRetry(err)
		}
		if err := b.journal.update(ctx, e.ID, `received_reaction='',reaction_retry_at=0`); err != nil {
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
		return b.journal.update(ctx, e.ID, `done_reaction=1,reaction_retry_at=0`)
	}
	if !clear && e.SentID == "" && e.ReceivedReaction == "" {
		id, err := b.feishu.addReaction(call, o.MessageID, "GoGoGo")
		if err != nil {
			return deferRetry(err)
		}
		return b.journal.update(ctx, e.ID, `received_reaction=?,reaction_retry_at=0`, id)
	}
	if !allowed {
		return b.journal.update(ctx, e.ID, `reaction_retry_at=?`, now.Add(receivedLifetime).UnixMilli())
	}
	return nil
}

type logEntry struct {
	Cursor int64  `json:"cursor"`
	Kind   string `json:"kind"`
	Data   struct {
		ItemID        string `json:"item_id"`
		ReplyID       string `json:"reply_id"`
		Text          string `json:"text"`
		MessageID     string `json:"message_id"`
		DeliveryState string `json:"delivery_state"`
		Outcome       string `json:"outcome"`
	} `json:"data"`
}

type connieClient struct {
	http  *daemon.HTTP
	token string
	space string
}

func (c *connieClient) submit(ctx context.Context, request json.RawMessage) (string, error) {
	var response struct {
		MessageID string `json:"message_id"`
	}
	raw, err := c.http.Request(ctx, http.MethodPost, daemon.Route("spaces", c.space, "messages"), c.token, request, 2<<20)
	if err != nil {
		return "", err
	}
	if json.Unmarshal(raw, &response) != nil || response.MessageID == "" {
		return "", errors.New("Connie did not return a message ID")
	}
	return response.MessageID, nil
}

func (c *connieClient) log(ctx context.Context, after int64) ([]logEntry, error) {
	path := daemon.Route("spaces", c.space, "log") + "?after=" + strconv.FormatInt(after, 10) + "&limit=" + strconv.Itoa(logPageSize)
	raw, err := c.http.Request(ctx, http.MethodGet, path, c.token, nil, 16<<20)
	if err != nil {
		return nil, err
	}
	return decodeReplyLog(raw)
}

func decodeReplyLog(raw json.RawMessage) ([]logEntry, error) {
	var response struct {
		Items []logEntry `json:"items"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, err
	}
	return response.Items, nil
}
