// Package shared contains the private types used by Team and its roles.
package shared

import (
	"cmp"
	"context"
	"net/http"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/prompt"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/serverapi"
)

// Resources are shared by all roles on the same device.
type Resources struct {
	*auth.Client
	Store *store.Store
}

const CooperativeNotice = "cooperative_inbox"

func WakesRouter(w model.Event) bool {
	return w.Kind == "wake" && !w.Notification
}

// Summary is read using the same scoped credentials as the actual inbox.
type Summary struct {
	Count        int   `json:"unread_count"`
	First        int64 `json:"first_unread"`
	Latest       int64 `json:"latest_cursor"`
	Unread       bool  `json:"item_unread"`
	ReplyPending bool  `json:"reply_pending"`
}

func (d Resources) Summary(ctx context.Context, token, space, worker, item string) (Summary, error) {
	path := serverapi.Route("spaces", space, "inbox")
	if worker != "" {
		path = serverapi.Route("spaces", space, "workers", worker, "inbox")
	}
	if item != "" {
		if !serverapi.ValidID(item) {
			return Summary{}, runtime.ErrBinding
		}
		path += "/" + item
	}
	result := Summary{Count: -1}
	if err := d.AsRole(ctx, token, http.MethodGet, path+"?view=summary", "", nil, &result); err != nil {
		return Summary{}, err
	}
	if result.Count < 0 || (result.Count > 0 && (result.First <= 0 || result.First > result.Latest)) || result.Unread && result.Count == 0 {
		return Summary{}, runtime.ErrBinding
	}
	return result, nil
}

// A read may have raced the pending local handoff.
func (d Resources) MarkRead(w model.Event) error {
	w.Delivery, w.RemindAt = "read", 0
	return d.Store.Transaction(func(tx *store.Tx) error { return tx.Save(store.Inbox, w.ID, w) })
}

type DeliveryKind uint8

const (
	NoDelivery DeliveryKind = iota
	Direct
	Reminder
	Unsupported
	RetireRouter
)

// Direct deliveries keep credentials inside Target. Inbox only needs the
// prepared input and the identifiers for the receipt.
type Delivery struct {
	FirstUnread    int64
	Router         bool
	Kind           DeliveryKind
	Target         managed.Destination
	Input          runtime.Input
	Session, Claim string
}

func NewDirectDelivery(host managed.Host, event model.Event, spec model.Spec, input runtime.Input) Delivery {
	if input.Text == "" && len(input.Images) == 0 {
		input.Text = cmp.Or(event.Instruction, prompt.SpaceUpdate(event.Space))
	}
	spec.Space, spec.Work = event.Space, event.ID
	return Delivery{Kind: Direct, Target: managed.BindDestination(host, spec), Input: input, Session: spec.Session, Claim: spec.Claim}
}

// An ambiguous host start needs an observation, never a second Start.
// The durable starting/unknown record prevents replay by the inbox.
func UnconfirmedStart(err error) error {
	if err != nil {
		return err
	}
	return runtime.ErrUnavailable
}

// WorkerReminder keeps routing metadata separate from the sender's text.
func WorkerReminder(w *model.Event, count int) string {
	return WorkerReminderHeader(w) + " " + prompt.InboxReminder(count, "connie inbox --item "+w.ID)
}

func WorkerReminderHeader(w *model.Event) string {
	sender, route := "Connie", prompt.Instruction("deliveries.worker-context")
	switch w.Kind {
	case "task":
		sender, route = "router", prompt.Instruction("deliveries.worker-task")
	case "cancel":
		route = prompt.Instruction("deliveries.worker-cancel")
	case "steer":
		sender, route = "router", prompt.Instruction("deliveries.worker-steer")
	case "message", "reply":
		if w.SenderRole == "user" || w.ReplyID != "" {
			sender, route = "user", prompt.Instruction("deliveries.worker-user")
		} else if w.SenderRole == "router" || w.Kind == "reply" {
			sender, route = "router", prompt.Instruction("deliveries.worker-router")
		}
	}
	return prompt.DeliveryHeader(w.Space, w.Kind, w.ID, sender, cmp.Or(w.TaskData.ID, w.Task), w.Reference) + " " + route
}
