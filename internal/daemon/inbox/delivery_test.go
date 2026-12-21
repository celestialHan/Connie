package inbox

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
)

func TestFeishuDeliveryRequiresRouterWriteback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := team.NewHost(t.Context(), team.HostConfig{Mock: true})
		defer rt.Close()
		d := &service{Config: Config{Store: daemontest.Store(t)}}
		openInbox(t, d, team.Config{Store: d.Store, Host: rt.GetHost(), Mode: rt.Mode()})
		w := model.Event{ID: "feishu-message", Space: "space", Kind: "message", TargetRole: "router",
			Text: "飞书问题", Origin: json.RawMessage(`{"channel":"feishu"}`)}
		submitEntry(t, d, team.Entry{Event: w})
		var saved model.Event
		var found bool
		if err := d.Store.Transaction(func(tx *store.Tx) error {
			var err error
			found, err = tx.Get(store.Inbox, w.ID, &saved)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !found || saved.Delivery != "unsupported" {
			t.Fatalf("delivery state = %q, found = %v", saved.Delivery, found)
		}
	})
}

type approvalReviewHost struct {
	team.Host
	request  team.CommandApproval
	reviewed model.Spec
	prompt   string
}

func (h *approvalReviewHost) Probe() runtime.Capabilities {
	return runtime.Capabilities{Backend: "app-server"}
}

func (h *approvalReviewHost) WorkerApprovalForReview(space, id string) (team.CommandApproval, bool) {
	return h.request, space == "space" && id == h.request.ID
}

func (h *approvalReviewHost) Input(ctx context.Context, spec model.Spec, text string, images ...runtime.Image) (model.Evidence, error) {
	h.reviewed, h.prompt = spec, text
	return model.Evidence{Spec: spec, Verified: true}, nil
}

func TestWorkerCommandNoticeDeliveredAsDedicatedRouterReview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const approvalID = "approval-id"
		h := &approvalReviewHost{request: team.CommandApproval{
			ID: approvalID, Command: "touch /sample/output", CWD: "/workspace", Worker: "worker", Task: "task",
		}}
		d := &service{Config: Config{Store: daemontest.Store(t), Client: &auth.Client{ID: "daemon"}}}
		openInbox(t, d, team.Config{Client: d.Client, Store: d.Store, Host: h})
		notice := model.Event{ID: "notice", Daemon: d.Client.ID, Space: "space", Kind: "message", TargetRole: "router",
			Notification: true, Worker: "worker", Task: "task", Approval: approvalID}
		body, err := json.Marshal(notice)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Store.Transaction(func(tx *store.Tx) error {
			if err := tx.Save(store.Router, "space", model.Execution{ID: "space", Space: "space", State: "running",
				Spec: model.Spec{Space: "space", Claim: "router-claim", Session: "router-session"}}); err != nil {
				return err
			}
			if err := tx.Save(store.Queue, "task", model.Execution{ID: "task", Space: "space", State: "running", Worker: "worker",
				Spec: model.Spec{Task: "task", Work: "task-inbox"}}); err != nil {
				return err
			}
			return tx.Save(store.Inbox, "task-inbox", model.Event{TaskData: model.TaskData{Text: "Create a sample file."}})
		}); err != nil {
			t.Fatal(err)
		}
		submitEntry(t, d, team.Entry{Event: notice, Record: store.Record{ID: notice.ID, JSON: body}})
		if h.reviewed.ApprovalReview != approvalID || h.reviewed.Work != notice.ID || h.reviewed.ReplyMessageID != "" ||
			!strings.Contains(h.prompt, h.request.Command) || !strings.Contains(h.prompt, "Create a sample file.") ||
			!strings.Contains(h.prompt, "exactly reject") || !strings.Contains(h.prompt, "exactly forward") ||
			strings.Contains(h.prompt, "already authorized by the user") {
			t.Fatalf("unexpected Router review: %+v, %s", h.reviewed, h.prompt)
		}
		h.request = team.CommandApproval{}
		h.prompt = ""
		submitEntry(t, d, team.Entry{Event: notice, Record: store.Record{ID: notice.ID, JSON: body}})
		if h.prompt != "" {
			t.Fatal("delivered a review after the handoff")
		}
	})
}

func TestReminderCoalescesUntilReadAndPreservesReceipt(t *testing.T) {
	db := daemontest.Store(t)
	h := service{Config: Config{Store: db}}
	calls := 0
	target := func(ctx context.Context, input runtime.Input) runtime.DeliveryResult {
		calls++
		return runtime.DeliveryResult{Status: runtime.Delivered}
	}
	deliver := func(id string, first int64, retry bool) {
		t.Helper()
		event := model.Event{Space: "space", ID: id, Kind: "message"}
		if retry {
			event.RemindAt = 1
			event.Delivery = "delivered"
		}
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		entry := team.Entry{Event: event, Record: store.Record{ID: id, JSON: raw}}
		delivery := team.Delivery{Kind: team.Direct, Session: "session", FirstUnread: first, Target: target}
		if err := h.deliverEvent(t.Context(), entry, delivery); err != nil {
			t.Fatal(err)
		}
	}
	deliver("first", 3, false)
	deliver("second", 3, false)
	if calls != 1 {
		t.Fatal("duplicate outstanding reminder")
	}
	if err := db.Transaction(func(tx *store.Tx) error {
		if err := tx.Remove(store.Outbox, "delivery:first:delivered"); err != nil {
			return err
		}
		return tx.Save(store.Sessions, "reminder:session:space:session:0", reminder{First: 3, Until: 1})
	}); err != nil {
		t.Fatal(err)
	}
	deliver("first", 3, true)
	if rows, err := db.Rows(store.Outbox); err != nil || len(rows) != 0 || calls != 2 {
		t.Fatal("repeat changed the receipt", rows, err)
	}
	deliver("second", 8, false)
	if calls != 3 {
		t.Fatal("new unread head should trigger a new notification")
	}
}
