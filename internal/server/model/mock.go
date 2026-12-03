package model

import (
	"connie/internal/pkg/wirejson"
)

type Source struct {
	MessageRef           string
	Initiator            string
	AuthorizationRef     string
	Target               []any
	ContentHash          string
	ReplyRef             string
	ConfirmationRequired bool
	AllowCancel          bool
	ReplyOutcome         string
}

func (s Source) Matches(p Object) bool {
	return wirejson.Str(wirejson.Obj(p, "source"), "message_ref") == s.MessageRef &&
		wirejson.Str(p, "initiator") == s.Initiator && wirejson.Str(p, "authorization_ref") == s.AuthorizationRef &&
		wirejson.Str(p, "content_hash") == s.ContentHash && wirejson.Same(ProjectionTarget(wirejson.Obj(p, "target")), s.Target)
}

type Seed struct {
	Media, Hash string
	Bytes       []byte
}

type ConfirmationView struct {
	State       string  `json:"state"`
	ExpiresAt   *int64  `json:"expires_at"`
	BindingHash *string `json:"binding_hash"`
}
