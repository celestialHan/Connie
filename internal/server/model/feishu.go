package model

import (
	"context"
	"encoding/json"
)

// FeishuApp is installed by the server owner. App ID is the key in Options.FeishuApps.
type FeishuApp struct {
	EncryptKey        string
	VerificationToken string
	TenantKey         string
	InitiatorOpenIDs  []string
}

// FeishuDelivery contains only the normalized fields used by the receiver.
// MessageContent is untrusted user input. A delivery does not authorize dispatch.
type FeishuDelivery struct {
	AppID, TenantKey, EventID, EventType   string
	ActorOpenID, MessageID, MessageContent string
	Challenge                              string
	Confirmation                           *FeishuConfirmation
}

// FeishuConfirmationBinding comes from a server-owned record created when the
// original card was issued. Each button has its own opaque reference.
type FeishuConfirmationBinding struct {
	AppID, TenantKey, InitiatorOpenID, CardMessageID string
	OriginalDispatch                                 Envelope
	Decision, BindingHash                            string
	ExpiresAt                                        int64 // Unix milliseconds
}

type FeishuConfirmationResolver interface {
	LookupFeishuConfirmation(ctx context.Context, appID, tenantKey, reference string) (FeishuConfirmationBinding, error)
}

type FeishuConfirmation struct {
	TaskID, ContentHash, BindingHash, Decision string
	ExpiresAt                                  int64
	Target                                     Object
}

type FeishuEntry struct {
	ID, ConnieID, ReplyID, ReplyText, SentID, ReceivedReaction string
	Incoming, Request                                          json.RawMessage
	AcceptedAt, FirstSend, RetryAt, ReactionRetryAt            int64
	Offset                                                     int
	DoneReaction                                               bool
	StopReason                                                 string
}
