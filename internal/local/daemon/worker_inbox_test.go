package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
)

const blanketAuthorization = "already authorized by the user"

type degradedWorkerHost struct{ host.Host }

func (degradedWorkerHost) Probe() host.Capabilities {
	return host.Capabilities{Backend: "app-server", State: "degraded", Resume: true}
}

func TestDegradedWorkerKeepsDeliveriesQueued(t *testing.T) {
	d := &Daemon{ID: "daemon", Host: degradedWorkerHost{}, Store: setupStore(t)}
	for _, kind := range []string{"message", "reply", "steer"} {
		w := work{ID: kind, Daemon: d.ID, Kind: kind, TargetRole: "worker", Delivery: "queued"}
		if err := d.Store.Transaction(func(tx *localstore.Tx) error {
			return tx.Save(localstore.Inbox, w.ID, w)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.process(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := d.Store.Rows(localstore.Inbox)
	if err != nil || len(rows) != 3 {
		t.Fatal("lost queued work", err)
	}
	for _, row := range rows {
		var w work
		if json.Unmarshal(row.JSON, &w) != nil || w.Delivery != "queued" {
			t.Fatal("worker delivery became terminal", row.ID)
		}
	}
	if receipts, err := d.Store.Rows(localstore.Outbox); err != nil || len(receipts) != 0 {
		t.Fatal("unexpected terminal receipt", err)
	}
}

func expectedCollaborationHeader(space string) string {
	return "[Connie space=" + space + " kind="
}

func TestRouterInboxReminderReplyAndResult(t *testing.T) {
	for _, tc := range []struct {
		kind, sender, route string
	}{
		{"reply", "user", "decision"},
		{"result_available", "Connie", "space log"},
		{"question", "worker/reviewer", "via reply"},
		{"message", "worker/reviewer", "via send"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			item := work{ID: "item-id", Space: "space-id", Kind: tc.kind, Worker: "reviewer", TargetRole: "router", Text: "Which directory?"}
			prompt := routerInboxReminder(item)
			if tc.kind == "result_available" && (item.pmoMessage() || !strings.Contains(prompt, "original goal") || !strings.Contains(prompt, "no automatic PMO reply")) {
				t.Fatalf("result review route missing: %q", prompt)
			}
			if !strings.HasPrefix(prompt, expectedCollaborationHeader(item.Space)+tc.kind+" item=item-id from="+tc.sender+"]") ||
				!strings.HasSuffix(prompt, item.Text) || !strings.Contains(prompt, tc.route) ||
				strings.Contains(prompt, "connie inbox") || strings.Contains(prompt, blanketAuthorization) {
				t.Fatalf("unexpected reminder: %q", prompt)
			}
		})
	}
}

func TestManagedInboxReminderScopesAssignmentAuthorization(t *testing.T) {
	for _, tc := range []struct {
		kind, sender, route string
	}{
		{"cancel", "", "Stop the referenced task"},
		{"steer", "", "running task only"},
		{"message", "user", "to the user"},
		{"message", "router", "with the Router"},
		{"reply", "", "with the Router"},
		{"task", "", "via report"},
	} {
		t.Run(tc.kind+"-"+tc.sender, func(t *testing.T) {
			item := work{ID: "item-id", Space: "space-id", Kind: tc.kind, SenderRole: tc.sender}
			const body = "Review a2 only. Do not edit code."
			prompt := managedInboxReminder(item, body)
			if !strings.HasPrefix(prompt, expectedCollaborationHeader(item.Space)+tc.kind+" item=item-id") ||
				!strings.HasSuffix(prompt, body) || !strings.Contains(prompt, tc.route) ||
				strings.Contains(prompt, "Claimed task") != (tc.kind == "task") ||
				strings.Contains(prompt, "action=ack") || strings.Contains(prompt, blanketAuthorization) {
				t.Fatalf("unexpected reminder: %q", prompt)
			}
		})
	}
}

type inboxNotificationHost struct {
	*recoveryWorker
	notifications []host.Evidence
	degraded      bool
}

func (h *inboxNotificationHost) Probe() host.Capabilities {
	if h.degraded {
		return degradedWorkerHost{}.Probe()
	}
	return h.recoveryWorker.Probe()
}

func (h *inboxNotificationHost) Input(ctx context.Context, spec host.Spec, text string, images ...host.Image) (host.Evidence, error) {
	if spec.Worker == "" && !strings.Contains(text, "kind=worker_message_notice ") {
		return h.recoveryWorker.Input(ctx, spec, text, images...)
	}
	spec.Text = text
	receipt := host.Evidence{Spec: spec, Verified: true, Owned: true}
	h.notifications = append(h.notifications, receipt)
	return receipt, nil
}

func (h *inboxNotificationHost) Interrupt(ctx context.Context, spec host.Spec, turn string) error {
	if spec.Task != h.reserved || turn != h.proof.Turn {
		return host.ErrBinding
	}
	return nil
}

func TestDaemonServerIntegrationManagedWorkerUsesTheSameInbox(t *testing.T) {
	f, runtime, dispatch, space := newWorkerFixture(t)
	ctx, d := t.Context(), f.d
	h := &inboxNotificationHost{recoveryWorker: runtime}
	d.Host = h
	if err := d.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	router, _, err := d.get(localstore.Router, space)
	if err != nil {
		t.Fatal(err)
	}
	token, err := d.role(ctx, object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	var roster struct{ Workers []worker }
	if err := d.asRole(ctx, token, http.MethodGet, collabclient.Route("spaces", space, "workers"), "", nil, &roster); err != nil ||
		len(roster.Workers) != 1 {
		t.Fatalf("expected one managed Worker: %v", err)
	}
	workerID := roster.Workers[0].ID
	sent := f.post(token, collabclient.Route("spaces", space, "workers", workerID, "messages"), "direct-message", object{"text": "Message body in the inbox"})
	item := sent["work_id"].(string)
	h.degraded = true
	if err := d.Cycle(ctx); err != nil || len(h.notifications) != 0 {
		t.Fatal("delivery while worker unavailable", err)
	}
	h.degraded = false
	if err := d.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.notifications) != 1 {
		t.Fatalf("received %d notifications", len(h.notifications))
	}
	notification := h.notifications[0]
	if notification.InboxItem != item || notification.Session != runtime.binding.Session ||
		!strings.HasPrefix(notification.Text, expectedCollaborationHeader(space)) ||
		!strings.Contains(notification.Text, "Message body in the inbox") ||
		!strings.Contains(notification.Text, "from=router") ||
		!strings.Contains(notification.Text, "item="+item) {
		t.Fatalf("incorrect reminder %q", notification.Text)
	}
	read := func(proof host.Evidence, item, action string) (json.RawMessage, error) {
		return d.workerInboxTool(ctx, proof, proof.Credential, item, action, 0)
	}
	body, err := read(notification, item, "read")
	if err != nil || !strings.Contains(string(body), "Message body in the inbox") || strings.Contains(string(body), `"read":true`) {
		t.Fatalf("unexpected inbox item %s: %v", body, err)
	}
	for range 2 {
		if _, err := read(notification, item, "ack"); err != nil {
			t.Fatalf("authorized ACK or its replay failed: %v", err)
		}
	}
	body, err = read(notification, item, "read")
	if err != nil || !strings.Contains(string(body), `"read":true`) {
		t.Fatalf("missing read confirmation %s: %v", body, err)
	}
	taskID := dispatch("managed-inbox-task")
	if err := d.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	task := runtime.proof
	if runtime.starts != 1 || task.Task != taskID || task.InboxItem == "" ||
		!strings.HasPrefix(task.Text, expectedCollaborationHeader(space)) ||
		!strings.Contains(task.Text, "run controlled task") ||
		!strings.Contains(task.Text, "task="+taskID) ||
		!strings.Contains(task.Text, "via report") {
		t.Fatalf("unexpected task start %q", task.Text)
	}
	body, err = read(task, task.InboxItem, "read")
	if err != nil || !strings.Contains(string(body), taskID) || !strings.Contains(string(body), "run controlled task") {
		t.Fatalf("task missing from inbox %s: %v", body, err)
	}
	for _, action := range []string{"read", "ack"} {
		var fault *collabclient.HTTPError
		if _, err := read(task, item, action); !errors.As(err, &fault) || fault.Status != http.StatusForbidden {
			t.Fatalf("task credential could %s a separate inbox item: %v", action, err)
		}
	}
	path := collabclient.Route("spaces", space, "workers", workerID, "inbox", item, "ack")
	var fault *collabclient.HTTPError
	if err := d.asRole(ctx, task.Credential, http.MethodPost, path, "different-request", object{}, nil); !errors.As(err, &fault) ||
		fault.Status != http.StatusForbidden {
		t.Fatalf("task credential accepted a new ACK for a separate inbox item: %v", err)
	}

	const reason = "Stop processing the superseded task"
	f.post(token, collabclient.Route("spaces", space, "tasks", taskID, "cancel"), "managed-inbox-cancel", object{"reason": reason})
	if err := d.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.notifications) != 2 {
		t.Fatalf("expected the message and cancel notifications, got %d", len(h.notifications))
	}
	cancel := h.notifications[1]
	if cancel.Worker != workerID || cancel.Session != task.Session || cancel.InboxItem == "" ||
		!strings.HasPrefix(cancel.Text, expectedCollaborationHeader(space)) ||
		!strings.Contains(cancel.Text, reason) || !strings.Contains(cancel.Text, "kind=cancel") ||
		!strings.Contains(cancel.Text, "item="+cancel.InboxItem) || strings.Contains(cancel.Text, blanketAuthorization) {
		t.Fatalf("incorrect cancel reminder for Worker %q, session %q, item %q: %q", cancel.Worker, cancel.Session, cancel.InboxItem, cancel.Text)
	}
}

func TestWorkerInboxPagesLongTextOnUTF8Boundary(t *testing.T) {
	const item = "item"
	text := "a" + strings.Repeat("详", 33001)
	const quote = `{"cursor":112,"text":"quoted context"}`
	for _, fixture := range []struct {
		role string
		data object
	}{
		{"user", object{"text": text, "sender_role": "user", "reply_to": json.RawMessage(quote)}},
		{"router", object{"text": text, "sender_role": "router", "from": "space", "item_id": "original"}},
	} {
		t.Run(fixture.role, func(t *testing.T) {
			raw, err := json.Marshal(object{"kind": "message", "data": fixture.data})
			if err != nil {
				t.Fatal(err)
			}
			read := func(offset int) (string, int) {
				t.Helper()
				payload, err := workerInboxPart(raw, item, offset)
				if err != nil {
					t.Fatal(err)
				}
				var part struct {
					Text       string
					SenderRole string          `json:"sender_role"`
					NextOffset int             `json:"next_offset"`
					ReplyTo    json.RawMessage `json:"reply_to"`
					From       string          `json:"from"`
					WorkID     string          `json:"work_id"`
					ItemID     string          `json:"item_id"`
				}
				if err := json.Unmarshal(payload, &part); err != nil {
					t.Fatal(err)
				}
				if part.SenderRole != fixture.role {
					t.Fatalf("sender role at offset %d = %q, want %q", offset, part.SenderRole, fixture.role)
				}
				switch fixture.role {
				case "user":
					wantQuote := ""
					if offset == 0 {
						wantQuote = quote
					}
					if string(part.ReplyTo) != wantQuote {
						t.Fatalf("quote at offset %d = %s, want %s", offset, part.ReplyTo, wantQuote)
					}
				case "router":
					if part.From != "space" || part.WorkID != item || part.ItemID != "original" {
						t.Fatalf("unexpected router fields at offset %d: from=%q work_id=%q item_id=%q",
							offset, part.From, part.WorkID, part.ItemID)
					}
				}
				return part.Text, part.NextOffset
			}
			first, offset := read(0)
			if offset != len(first) || offset == 0 {
				t.Fatalf("invalid next offset %d", offset)
			}
			last, next := read(offset)
			if next != 0 || first+last != text {
				t.Fatal("pagination changed the original text")
			}
		})
	}
}

func TestDaemonServerIntegrationDirectWorkerMessageNotifiesRouterWithoutABoundReply(t *testing.T) {
	f, runtime, _, space := newWorkerFixture(t)
	d := f.d
	h := &inboxNotificationHost{recoveryWorker: runtime}
	d.Host = h

	members, err := d.Store.Rows(localstore.Worker)
	if err != nil || len(members) != 1 {
		t.Fatalf("expected one attached Worker: %v", err)
	}
	path := collabclient.Route("workbench", "spaces", space, "workers", members[0].ID, "messages")
	payload := []byte(`{"request_id":"direct-from-user","text":"Direct message for the Worker"}`)
	req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, bytes.NewReader(payload))
	req.Header.Set("Origin", "http://localhost")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer user-test")
	response := httptest.NewRecorder()
	f.api.ServeHTTP(response, req)
	if response.Code != http.StatusAccepted {
		t.Fatalf("send HTTP %d: %s", response.Code, response.Body)
	}
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}

	var workerNotifications, routerNotifications int
	for _, notice := range h.notifications {
		if notice.Worker != "" {
			if !strings.Contains(notice.Text, "from=user") || strings.Contains(notice.Text, "Claimed task") {
				t.Fatalf("direct user message misclassified: %q", notice.Text)
			}
			workerNotifications++
			continue
		}
		if notice.ReplyMessageID != "" || !strings.Contains(notice.Text, "for your awareness only") ||
			!strings.Contains(notice.Text, "kind=worker_message_notice") || !strings.Contains(notice.Text, "Direct message for the Worker") ||
			!strings.HasPrefix(notice.Text, expectedCollaborationHeader(space)) ||
			!strings.Contains(notice.Text, "Do not forward it or reply to it.") ||
			strings.Contains(notice.Text, blanketAuthorization) {
			t.Fatalf("incorrect Router reminder: %+v", notice.Spec)
		}
		routerNotifications++
	}
	if workerNotifications != 1 || routerNotifications != 1 {
		t.Fatalf("expected a reminder for each inbox, got Worker=%d Router=%d", workerNotifications, routerNotifications)
	}
}

type approvalReviewHost struct {
	host.Host
	request  host.CommandApproval
	reviewed host.Spec
	prompt   string
}

func (h *approvalReviewHost) Probe() host.Capabilities {
	return host.Capabilities{Backend: "app-server"}
}

func (h *approvalReviewHost) WorkerApprovalForReview(space, id string) (host.CommandApproval, bool) {
	return h.request, space == "space" && id == h.request.ID
}

func (h *approvalReviewHost) Input(ctx context.Context, spec host.Spec, text string, images ...host.Image) (host.Evidence, error) {
	h.reviewed, h.prompt = spec, text
	return host.Evidence{Spec: spec, Verified: true}, nil
}

func TestWorkerCommandNoticeDeliveredAsDedicatedRouterReview(t *testing.T) {
	const approvalID = "approval-id"
	h := &approvalReviewHost{request: host.CommandApproval{
		ID: approvalID, Command: "touch /sample/output", CWD: "/workspace", Worker: "worker", Task: "task",
	}}
	d := &Daemon{Store: setupStore(t), Host: h, ID: "daemon"}
	notice := work{ID: "notice", Daemon: d.ID, Space: "space", Kind: "message", TargetRole: "router",
		Notification: true, Worker: "worker", Task: "task", Approval: approvalID}
	body, err := json.Marshal(notice)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Store.Transaction(func(tx *localstore.Tx) error {
		if err := tx.Save(localstore.Router, "space", row{ID: "space", Space: "space", State: "running",
			Spec: host.Spec{Space: "space", Claim: "router-claim", Session: "router-session"}}); err != nil {
			return err
		}
		if err := tx.Save(localstore.Queue, "task", row{ID: "task", Space: "space", State: "running", Worker: "worker",
			Spec: host.Spec{Task: "task", Work: "task-inbox"}}); err != nil {
			return err
		}
		return tx.Save(localstore.Inbox, "task-inbox", work{TaskData: taskData{Text: "Create a sample file."}})
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.deliver(t.Context(), notice, localstore.Record{ID: notice.ID, JSON: body}); err != nil {
		t.Fatal(err)
	}
	if h.reviewed.ApprovalReview != approvalID || h.reviewed.Work != notice.ID || h.reviewed.ReplyMessageID != "" ||
		!strings.Contains(h.prompt, h.request.Command) || !strings.Contains(h.prompt, "Create a sample file.") ||
		!strings.Contains(h.prompt, "exactly reject") || !strings.Contains(h.prompt, "exactly forward") ||
		strings.Contains(h.prompt, blanketAuthorization) {
		t.Fatalf("unexpected Router review: %+v, %s", h.reviewed, h.prompt)
	}
	h.request = host.CommandApproval{}
	h.prompt = ""
	if err := d.deliver(t.Context(), notice, localstore.Record{ID: notice.ID, JSON: body}); err != nil {
		t.Fatal(err)
	}
	if h.prompt != "" {
		t.Fatal("delivered a review after the handoff")
	}
}

func TestRouterConversationReminder(t *testing.T) {
	w := work{ID: "letter", Space: "space", Worker: "worker", Kind: "message", TargetRole: "router"}
	prompt := routerInboxReminder(w)
	if w.pmoMessage() || !strings.Contains(prompt, "item=letter from=worker/worker]") || !strings.Contains(prompt, "via send") ||
		strings.Contains(prompt, "final response to the user") {
		t.Fatalf("unexpected Worker message reminder: %q", prompt)
	}
}

func TestControlledSendAndNativeAskUseConversationMessages(t *testing.T) {
	f, runtime, _, space := newWorkerFixture(t)
	d := f.d
	router, _, err := d.get(localstore.Router, space)
	if err != nil {
		t.Fatal(err)
	}
	routerToken, err := d.role(t.Context(), object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	var roster struct{ Workers []worker }
	if err := d.asRole(t.Context(), routerToken, http.MethodGet, collabclient.Route("spaces", space, "workers"), "", nil, &roster); err != nil || len(roster.Workers) != 1 {
		t.Fatalf("expected one Worker: %v", err)
	}
	w := roster.Workers[0]
	letter := f.post(routerToken, collabclient.Route("spaces", space, "workers", w.ID, "messages"), "router-letter", object{"text": "Hi Worker"})
	item := letter["work_id"].(string)
	reply, err := d.controlledSession(t.Context(), sessionCommand{
		Op: "controlled_send", Worker: w.ID, Space: space, Session: w.Session, Item: item, Request: "controlled-letter", Text: "Hi Router",
	})
	if err != nil {
		t.Fatal(err)
	}
	proof := runtime.binding
	proof.Worker, proof.Turn = w.ID, "turn"
	ask, err := d.hostTool(t.Context(), proof, "", "call", "ask", map[string]string{"text": "Where next?"})
	if err != nil {
		t.Fatal(err)
	}
	for i, response := range []any{reply, ask} {
		var sent struct {
			ID   string `json:"work_id"`
			Item string `json:"item_id"`
			Kind string
		}
		if err := json.Unmarshal(response.(json.RawMessage), &sent); err != nil || sent.Kind != "message" || sent.ID == "" ||
			i == 0 && sent.Item != item || i == 1 && sent.Item != "" {
			t.Fatalf("unexpected send result: %s (%v)", response, err)
		}
	}
}
