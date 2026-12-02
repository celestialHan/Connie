// Package im defines the boundary between Connie projects and IM adapters.
package im

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
)

var providerID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func ValidProvider(id string) bool { return providerID.MatchString(id) && id != "none" }

type Channel struct {
	ID         string `json:"id"`
	Name       string `json:"display_name"`
	ChatHint   string `json:"chat_hint,omitempty"`
	SenderHint string `json:"sender_hint,omitempty"`
	Reactions  bool   `json:"reactions"`
}

// Bot is a public catalog entry scoped to a Connie owner.
type Bot struct {
	ID, Name, Owner string
}

type Binding struct {
	SpaceID          string            `json:"-"`
	Revision         string            `json:"-"`
	Provider         string            `json:"provider"`
	BotID            string            `json:"bot_id"`
	ChatID           string            `json:"chat_id"`
	ChatName         string            `json:"chat_name,omitempty"`
	AllowedSenders   map[string]string `json:"allowed_senders"`
	DisableReactions bool              `json:"disable_reactions,omitempty"`
}

// Event is the portion of the project timeline needed for reply delivery.
type Event struct {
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
	ErrBindingInactive = errors.New("IM project binding is inactive")
	ErrMessageRejected = errors.New("IM message was rejected")
)

type Source interface {
	IMBindings(context.Context, string) ([]Binding, error)
	IMBindingActive(context.Context, Binding) (bool, error)
	SubmitIMMessage(context.Context, Binding, json.RawMessage) (string, error)
	IMReplyLog(context.Context, Binding, int64, int) ([]Event, error)
}

// Provider owns channel-specific validation, credentials and transport. Run
// serves all bindings for that provider until the Server context is cancelled.
type Provider interface {
	Channel() Channel
	Bots() []Bot
	ValidateBinding(Binding) error
	Run(context.Context, Source)
}
