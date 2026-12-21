package im

import (
	"context"
	"errors"

	"connie/internal/server/dal"
	"connie/internal/server/model"
)

type journal struct{ *dal.FeishuJournal }

func (j journal) ForBinding(binding string) Journal { return journal{j.Bind(binding)} }

func (j journal) QueueReplies(ctx context.Context, cursor int64, events []model.IMEvent) error {
	if len(events) == 0 {
		return nil
	}
	var changes []dal.FeishuUpdate
	for _, event := range events {
		if event.Cursor <= cursor {
			return errors.New("Connie log cursor did not advance")
		}
		cursor = event.Cursor
		var stoppedMessage, stopReason string
		switch event.Kind {
		case "delivery_receipt":
			if event.Data.DeliveryState == "failed" || event.Data.DeliveryState == "unsupported" {
				stoppedMessage, stopReason = event.Data.MessageID, "delivery_"+event.Data.DeliveryState
			}
		case "router_reply_closed":
			if event.Data.Outcome == "failed" || event.Data.Outcome == "cancelled" || event.Data.Outcome == "no_answer" {
				stoppedMessage, stopReason = event.Data.ItemID, "router_"+event.Data.Outcome
			}
		}

		if stoppedMessage != "" {
			changes = append(changes, dal.FeishuUpdate{MessageID: stoppedMessage, StopReason: stopReason})
		}
		if event.Kind == "reply" && event.Data.ItemID != "" && event.Data.ReplyID != "" && event.Data.Text != "" {
			changes = append(changes, dal.FeishuUpdate{MessageID: event.Data.ItemID, ReplyID: event.Data.ReplyID, Text: event.Data.Text})
		}
	}
	return j.ApplyReplies(ctx, cursor, changes)
}
