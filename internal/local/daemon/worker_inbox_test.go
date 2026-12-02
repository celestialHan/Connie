package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
)

type inboxNotificationHost struct {
	*recoveryWorker
	notifications []host.Evidence
}

func (h *inboxNotificationHost) Input(ctx context.Context, spec host.Spec, text string) (host.Evidence, error) {
	if spec.Worker == "" {
		return h.recoveryWorker.Input(ctx, spec, text)
	}
	spec.Text = text
	receipt := host.Evidence{Spec: spec, Verified: true, Owned: true}
	h.notifications = append(h.notifications, receipt)
	return receipt, nil
}

func TestManagedWorkerUsesTheSameInbox(t *testing.T) {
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
	if err := d.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.notifications) != 1 {
		t.Fatalf("received %d notifications", len(h.notifications))
	}
	notification := h.notifications[0]
	if notification.InboxItem != item || notification.Session != runtime.binding.Session ||
		!strings.Contains(notification.Text, inboxReminder) || strings.Contains(notification.Text, "Message body") {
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
		!strings.Contains(task.Text, inboxReminder) || strings.Contains(task.Text, "run controlled task") {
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
}

func TestWorkerInboxPagesLongTextOnUTF8Boundary(t *testing.T) {
	const item = "item"
	text := "a" + strings.Repeat("详", 33001)
	raw, err := json.Marshal(object{"kind": "reply", "data": object{"text": text}})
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
			NextOffset int `json:"next_offset"`
		}
		if err := json.Unmarshal(payload, &part); err != nil {
			t.Fatal(err)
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
}
