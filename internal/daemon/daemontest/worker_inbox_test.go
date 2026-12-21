package daemontest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/serverapi"
)

type inboxNotificationHost struct {
	*recoveryWorker
	notifications []model.Evidence
	degraded      bool
}

func (h *inboxNotificationHost) Probe() runtime.Capabilities {
	if h.degraded {
		return runtime.Capabilities{Backend: "app-server", State: "degraded", Resume: true}
	}
	return h.recoveryWorker.Probe()
}

func (h *inboxNotificationHost) Input(ctx context.Context, spec model.Spec, text string, images ...runtime.Image) (model.Evidence, error) {
	if spec.Worker == "" && !strings.Contains(text, "kind=worker_message_notice ") {
		return h.recoveryWorker.Input(ctx, spec, text, images...)
	}
	spec.Text = text
	receipt := model.Evidence{Spec: spec, Verified: true, Owned: true}
	h.notifications = append(h.notifications, receipt)
	return receipt, nil
}

func (h *inboxNotificationHost) Interrupt(ctx context.Context, spec model.Spec, turn string) error {
	if spec.Task != h.reserved || turn != h.proof.Turn {
		return runtime.ErrBinding
	}
	return nil
}

func TestIntegrationManagedWorkerUsesTheSameInbox(t *testing.T) {
	synctest.Test(t, checkManagedWorkerUsesTheSameInbox)
}

func checkManagedWorkerUsesTheSameInbox(t *testing.T) {
	h := &inboxNotificationHost{}
	f, rt, dispatch, space := newWorkerWithHost(t, func(worker *recoveryWorker) team.Host { h.recoveryWorker = worker; return h })
	ctx, d := t.Context(), f.Daemon
	if err := d.notify(ctx); err != nil {
		t.Fatal(err)
	}
	router, _, err := d.Store.GetExecution(store.Router, space)
	if err != nil {
		t.Fatal(err)
	}
	token, err := d.Role(ctx, object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	var roster struct{ Workers []model.Worker }
	if err := d.AsRole(ctx, token, http.MethodGet, serverapi.Route("spaces", space, "workers"), "", nil, &roster); err != nil ||
		len(roster.Workers) != 1 {
		t.Fatalf("expected one managed Worker: %v", err)
	}
	workerID := roster.Workers[0].ID
	sent := f.Post(token, serverapi.Route("spaces", space, "workers", workerID, "messages"), "direct-message", object{"text": "Message body in the inbox"})
	item := sent["work_id"].(string)
	h.degraded = true
	if err := d.notify(ctx); err != nil || len(h.notifications) != 0 {
		t.Fatal("delivery while worker unavailable", err)
	}
	h.degraded = false
	if err := d.notify(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.notifications) != 1 {
		t.Fatalf("received %d notifications", len(h.notifications))
	}
	notification := h.notifications[0]
	if notification.InboxItem != item || notification.Session != rt.binding.Session ||
		!strings.HasPrefix(notification.Text, expectedCollaborationHeader(space)) ||
		strings.Contains(notification.Text, "Message body in the inbox") || !strings.Contains(notification.Text, "unread. Read with") ||
		!strings.Contains(notification.Text, "from=router") ||
		!strings.Contains(notification.Text, "item="+item) {
		t.Fatalf("incorrect reminder %q", notification.Text)
	}
	callInbox := func(proof model.Evidence, item, action string) (json.RawMessage, error) {
		req := model.InboxQuery{Item: item}
		if action == "ack" {
			req.Item, req.Ack = "", item
		}
		result, err := d.Team.ReadInbox(ctx, team.TurnCaller(proof.Spec, proof.Credential, nil), req)
		if err != nil {
			return nil, err
		}
		return json.Marshal(result)
	}
	body, err := callInbox(notification, item, "read")
	if err != nil || !strings.Contains(string(body), "Message body in the inbox") || strings.Contains(string(body), `"read":true`) {
		t.Fatalf("unexpected inbox item %s: %v", body, err)
	}
	for range 2 {
		if _, err := callInbox(notification, item, "ack"); err != nil {
			t.Fatalf("authorized ACK or its replay failed: %v", err)
		}
	}
	body, err = callInbox(notification, item, "read")
	if err != nil || !strings.Contains(string(body), `"read":true`) {
		t.Fatalf("missing read confirmation %s: %v", body, err)
	}
	taskID := dispatch("managed-inbox-task")
	if err := d.notify(ctx); err != nil {
		t.Fatal(err)
	}
	task := rt.proof
	if rt.starts != 1 || task.Task != taskID || task.InboxItem == "" ||
		!strings.HasPrefix(task.Text, expectedCollaborationHeader(space)) ||
		strings.Contains(task.Text, "run controlled task") || !strings.Contains(task.Text, "unread. Read with") ||
		!strings.Contains(task.Text, "task="+taskID) ||
		!strings.Contains(task.Text, "via connie report result") {
		t.Fatalf("unexpected task start %q", task.Text)
	}
	body, err = callInbox(task, task.InboxItem, "read")
	if err != nil || !strings.Contains(string(body), taskID) || !strings.Contains(string(body), "run controlled task") {
		t.Fatalf("task missing from inbox %s: %v", body, err)
	}
	for _, action := range []string{"read", "ack"} {
		var fault *serverapi.HTTPError
		if _, err := callInbox(task, item, action); !errors.As(err, &fault) || fault.Status != http.StatusForbidden {
			t.Fatalf("task credential could %s a separate inbox item: %v", action, err)
		}
	}
	path := serverapi.Route("spaces", space, "workers", workerID, "inbox", item, "ack")
	var fault *serverapi.HTTPError
	if err := d.AsRole(ctx, task.Credential, http.MethodPost, path, "different-request", object{}, nil); !errors.As(err, &fault) ||
		fault.Status != http.StatusForbidden {
		t.Fatalf("task credential accepted a new ACK for a separate inbox item: %v", err)
	}

	const reason = "Stop processing the superseded task"
	f.Post(token, serverapi.Route("spaces", space, "tasks", taskID, "cancel"), "managed-inbox-cancel", object{"reason": reason})
	if err := d.notify(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.notifications) != 2 {
		t.Fatalf("expected the message and cancel notifications, got %d", len(h.notifications))
	}
	cancel := h.notifications[1]
	if cancel.Worker != workerID || cancel.Session != task.Session || cancel.InboxItem == "" ||
		!strings.HasPrefix(cancel.Text, expectedCollaborationHeader(space)) ||
		strings.Contains(cancel.Text, reason) || !strings.Contains(cancel.Text, "unread. Read with") || !strings.Contains(cancel.Text, "kind=cancel") ||
		!strings.Contains(cancel.Text, "item="+cancel.InboxItem) || strings.Contains(cancel.Text, blanketAuthorization) {
		t.Fatalf("incorrect cancel reminder for Worker %q, session %q, item %q: %q", cancel.Worker, cancel.Session, cancel.InboxItem, cancel.Text)
	}
}

func TestIntegrationDirectWorkerMessageNotifiesRouterWithoutABoundReply(t *testing.T) {
	synctest.Test(t, checkDirectWorkerMessageNotifiesRouterWithoutABoundReply)
}

func checkDirectWorkerMessageNotifiesRouterWithoutABoundReply(t *testing.T) {
	h := &inboxNotificationHost{}
	f, _, _, space := newWorkerWithHost(t, func(worker *recoveryWorker) team.Host { h.recoveryWorker = worker; return h })
	d := f.Daemon

	members, err := d.Store.Rows(store.Worker)
	if err != nil || len(members) != 1 {
		t.Fatalf("expected one attached Worker: %v", err)
	}
	path := serverapi.Route("workbench", "spaces", space, "workers", members[0].ID, "messages")
	payload := []byte(`{"request_id":"direct-from-user","text":"Direct message for the Worker"}`)
	req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, bytes.NewReader(payload))
	req.Header.Set("Origin", "http://localhost")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer user-test")
	response := httptest.NewRecorder()
	f.API.ServeHTTP(response, req)
	if response.Code != http.StatusAccepted {
		t.Fatalf("send HTTP %d: %s", response.Code, response.Body)
	}
	if err := d.notify(t.Context()); err != nil {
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
			!strings.Contains(notice.Text, "kind=worker_message_notice") || strings.Contains(notice.Text, "Direct message for the Worker") || !strings.Contains(notice.Text, "unread. Read with") ||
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

func TestIntegrationControlledSendUsesConversationMessages(t *testing.T) {
	synctest.Test(t, checkControlledSendUsesConversationMessages)
}

func checkControlledSendUsesConversationMessages(t *testing.T) {
	f, rt, _, space := newWorkerFixture(t)
	d := f.Daemon
	router, _, err := d.Store.GetExecution(store.Router, space)
	if err != nil {
		t.Fatal(err)
	}
	routerToken, err := d.Role(t.Context(), object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	var roster struct{ Workers []model.Worker }
	if err := d.AsRole(t.Context(), routerToken, http.MethodGet, serverapi.Route("spaces", space, "workers"), "", nil, &roster); err != nil || len(roster.Workers) != 1 {
		t.Fatalf("expected one Worker: %v", err)
	}
	w := roster.Workers[0]
	letter := f.Post(routerToken, serverapi.Route("spaces", space, "workers", w.ID, "messages"), "router-letter", object{"text": "Hi Worker"})
	item := letter["work_id"].(string)
	reply, err := d.Team.SendMessage(t.Context(), team.TurnCaller(model.Spec{Worker: w.ID, Space: space, Session: w.Session}, rt.binding.Credential, nil), "controlled-letter", "Hi Router", item)
	if err != nil {
		t.Fatal(err)
	}
	proof := rt.binding
	proof.Worker, proof.Turn = w.ID, "turn"
	ask, err := d.Team.SendMessage(t.Context(), team.TurnCaller(proof.Spec, proof.Credential, nil), "call", "Where next?", "")
	if err != nil {
		t.Fatal(err)
	}
	for i, sent := range []*model.MessageReceipt{reply, ask} {
		if sent == nil || sent.Kind != "message" || sent.ID == "" ||
			i == 0 && sent.Item != item || i == 1 && sent.Item != "" {
			t.Fatalf("unexpected send result: %+v", sent)
		}
	}
}
