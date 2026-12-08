package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
)

func TestDaemonServerIntegrationCooperativeInboxDeliversToOriginalCodexThread(t *testing.T) {
	ctx := t.Context()
	fixture := newRecoveryFixture(t, host.New(ctx, "", "", "app-server", true))
	d := fixture.d
	d.codexHome = filepath.Join(d.Workspace, "codex-home")
	const thread = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	rollout := filepath.Join(d.codexHome, "sessions", "2026", "12", "02", "rollout-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0700); err != nil {
		t.Fatal(err)
	}
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(object{"type": "session_meta", "payload": object{"id": thread, "cwd": outside}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollout, append(meta, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	candidate := agentadapter.Discover(ctx, d.Workspace, d.codexHome, "", "")
	if len(candidate) != 1 {
		t.Fatalf("expected one Codex candidate, got %v", candidate)
	}
	space := fixture.post("user-test", collabclient.Route("spaces"), "delivery-project", object{"name": "Deliver messages"})["space_id"].(string)
	command := sessionCommand{
		Op: "attach_cooperative", Session: candidate[0].ID, Space: space, CWD: outside, Name: "Delivery test",
		Request: "attach", Registration: strings.Repeat("a", 64),
	}
	value, err := d.coop(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	member := value.(membership)
	command.Epoch = strconv.FormatInt(member.Epoch, 10)
	if err := d.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	router, found, err := d.get(localstore.Router, space)
	if err != nil || !found {
		t.Fatalf("Router not ready: %v", err)
	}
	routerToken, err := d.role(ctx, object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	command.Op = "member_credential"
	value, err = d.coop(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	token := value.(credential).Token
	question := fixture.post(token, collabclient.Route("spaces", space, "questions"), "question", object{"text": "Which directory?"})
	reply := fixture.post(routerToken, collabclient.Route("spaces", space, "messages", question["work_id"].(string), "replies"), "reply",
		object{"text": "Use the approved workspace."})
	messagePath := collabclient.Route("spaces", space, "workers", member.ID, "messages")
	message := fixture.post(routerToken, messagePath, "send", object{"text": "New direct message"})
	replay := fixture.post(routerToken, messagePath, "send", object{"text": "New direct message"})
	if message["work_id"] != replay["work_id"] {
		t.Fatal("sending a repeated request created a second message")
	}
	dispatch := func(request string) string {
		return fixture.post(routerToken, collabclient.Route("spaces", space, "tasks"), request,
			object{"worker_id": member.ID, "instruction": "Check the project", "scope": fixture.scope})["task_id"].(string)
	}
	_, cancelled := dispatch("dispatch"), dispatch("cancelled")
	fixture.post(routerToken, collabclient.Route("spaces", space, "tasks", cancelled, "cancel"), "cancel", object{"reason": "No longer needed"})
	var prompts []string
	queue := func(ctx context.Context, target, prompt string) error {
		if target != thread {
			t.Fatalf("delivery targeted %s", target)
		}
		prompts = append(prompts, prompt)
		return nil
	}
	flush := func(queue func(ctx context.Context, thread, prompt string) error) error {
		return d.deliverCooperativePage(ctx, queue, func() { t.Error("unexpected ambiguous delivery") })
	}
	if err := flush(func(ctx context.Context, thread, prompt string) error { return host.ErrUnavailable }); !errors.Is(err, host.ErrUnavailable) {
		t.Fatalf("unstarted delivery returned %v", err)
	}
	for range 2 {
		if err := flush(queue); err != nil {
			t.Fatal(err)
		}
	}
	if len(prompts) != 1 || !strings.Contains(prompts[0], "connie inbox --session "+member.Session) ||
		!strings.HasPrefix(prompts[0], expectedCollaborationHeader(space)) ||
		!strings.Contains(prompts[0], "--item ITEM_ID --json") || !strings.Contains(prompts[0], "--ack ITEM_ID") {
		t.Fatalf("unexpected prompts: %v", prompts)
	}
	sections := strings.Split(prompts[0], "\n\n")
	if len(sections) != 6 ||
		!strings.HasPrefix(sections[1], "reply (") || !strings.HasSuffix(sections[1], "\nUse the approved workspace.\n"+executeInboxAssignment) ||
		!strings.HasPrefix(sections[2], "message (") || !strings.HasSuffix(sections[2], "\nNew direct message\n"+executeInboxAssignment) ||
		!strings.HasPrefix(sections[3], "task (") || !strings.HasSuffix(sections[3], "\nCheck the project\n"+executeInboxAssignment) ||
		!strings.HasPrefix(sections[4], "cancel (") || !strings.HasSuffix(sections[4], "):\nNo longer needed") ||
		strings.Contains(sections[4], executeInboxAssignment) || strings.Contains(sections[5], executeInboxAssignment) ||
		!strings.HasPrefix(sections[5], "Read inbox items with ") {
		t.Fatalf("expected authorization alongside each assignment and shared read/ack after the cancel: %q", prompts[0])
	}
	var inbox struct{ Items []cooperativeInboxItem }
	path := collabclient.Route("spaces", space, "workers", member.ID, "inbox")
	if err := d.asRole(ctx, token, http.MethodGet, path, "", nil, &inbox); err != nil {
		t.Fatal(err)
	}
	if len(inbox.Items) != 5 || inbox.Items[0].Data.State != "queued" {
		t.Fatalf("Codex queue acceptance must not ACK the reply: %+v", inbox.Items)
	}
	var detail struct{ Data struct{ Text string } }
	if err := d.asRole(ctx, token, http.MethodGet, path+"/"+reply["work_id"].(string), "", nil, &detail); err != nil ||
		detail.Data.Text != "Use the approved workspace." {
		t.Fatalf("reply is missing from the Worker inbox: %+v, %v", detail, err)
	}
	dispatch("task-only")
	if err := flush(queue); err != nil || len(prompts) != 2 ||
		!strings.Contains(prompts[1], "connie inbox --session "+member.Session) ||
		!strings.HasPrefix(prompts[1], expectedCollaborationHeader(space)) ||
		!strings.Contains(prompts[1], "Check the project") || !strings.Contains(prompts[1], executeInboxAssignment) {
		t.Fatalf("task-only reminder for an external working directory: %v, %v", prompts, err)
	}

	fixture.post(routerToken, messagePath, "before-large", object{"text": "Before the large message"})
	fixture.post(routerToken, messagePath, "large", object{"text": "Large message starts here. " + strings.Repeat("协", 45000)})
	fixture.post(routerToken, messagePath, "after-large", object{"text": "After the large message"})
	for range 4 {
		if err := flush(queue); err != nil {
			t.Fatal(err)
		}
	}
	if len(prompts) != 5 || !strings.Contains(prompts[2], "Before the large message") ||
		!strings.Contains(prompts[3], "Large message starts here.") || len(prompts[3]) > 120*1024 ||
		!strings.Contains(prompts[3], "Read the full body in the inbox before acting.") || !utf8.ValidString(prompts[3]) ||
		!strings.Contains(prompts[4], "After the large message") {
		t.Fatalf("expected three ordered reminders for the large page, got %d total", len(prompts))
	}

	cancelOnly := dispatch("cancel-only")
	fixture.post(routerToken, collabclient.Route("spaces", space, "tasks", cancelOnly, "cancel"), "cancel-only-reason", object{"reason": "Stop this task"})
	if err := flush(queue); err != nil || len(prompts) != 6 ||
		!strings.HasPrefix(prompts[5], expectedCollaborationHeader(space)) ||
		!strings.Contains(prompts[5], "\n\ncancel (") || !strings.Contains(prompts[5], "\nStop this task\n\n") ||
		!strings.Contains(prompts[5], "--item ITEM_ID --json") || !strings.Contains(prompts[5], "--ack ITEM_ID --json") ||
		strings.Contains(prompts[5], executeInboxAssignment) {
		t.Fatalf("unexpected cancel-only reminder: %d prompts, %v", len(prompts), err)
	}
}
