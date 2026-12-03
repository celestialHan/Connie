package model

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
)

var providerID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func ValidIMProvider(id string) bool { return providerID.MatchString(id) && id != "none" }

type IMChannel struct {
	ID         string `json:"id"`
	Name       string `json:"display_name"`
	ChatHint   string `json:"chat_hint,omitempty"`
	SenderHint string `json:"sender_hint,omitempty"`
	Reactions  bool   `json:"reactions"`
}

// IMBot is a public catalog entry scoped to a Connie owner.
type IMBot struct {
	ID, Name, Owner string
}

type IMBinding struct {
	SpaceID          string            `json:"-"`
	Revision         string            `json:"-"`
	Provider         string            `json:"provider"`
	BotID            string            `json:"bot_id"`
	ChatID           string            `json:"chat_id"`
	ChatName         string            `json:"chat_name,omitempty"`
	AllowedSenders   map[string]string `json:"allowed_senders"`
	DisableReactions bool              `json:"disable_reactions,omitempty"`
}

// IMEvent is the portion of the project timeline needed for reply delivery.
type IMEvent struct {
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

var (
	ErrIMBindingInactive = errors.New("IM project binding is inactive")
	ErrIMMessageRejected = errors.New("IM message was rejected")
)

type IMSource interface {
	IMBindings(ctx context.Context, provider string) ([]IMBinding, error)
	IMBindingActive(ctx context.Context, binding IMBinding) (bool, error)
	SubmitIMMessage(ctx context.Context, binding IMBinding, request json.RawMessage) (string, error)
	IMReplyLog(ctx context.Context, binding IMBinding, after int64, limit int) ([]IMEvent, error)
}

// IMProvider owns channel-specific validation, credentials and transport. Run
// serves all bindings for that provider until the Server context is cancelled.
type IMProvider interface {
	Channel() IMChannel
	Bots() []IMBot
	ValidateBinding(binding IMBinding) error
	Run(ctx context.Context, source IMSource)
}
