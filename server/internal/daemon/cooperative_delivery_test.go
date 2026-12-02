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

	"connie/server/internal/host"
	"connie/server/internal/localsession"
	"connie/server/internal/localstore"
)

func TestCooperativeInboxDeliversToOriginalCodexThread(t *testing.T) {
	ctx := t.Context()
	fixture := newRecoveryFixture(t, host.New(ctx, "", "", "app-server", true))
	d := fixture.d
	d.codexHome = filepath.Join(d.Workspace, "codex-home")
	const thread = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	rollout := filepath.Join(d.codexHome, "sessions", "2026", "12", "02", "rollout-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0700); err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(object{"type": "session_meta", "payload": object{"id": thread, "cwd": d.Workspace}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollout, append(meta, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	candidate := localsession.Discover(ctx, d.Workspace, d.codexHome, "", "")
	if len(candidate) != 1 {
		t.Fatalf("expected one Codex candidate, got %v", candidate)
	}
	space := fixture.post("user-test", Route("spaces"), "delivery-project", object{"goal": "Deliver messages"})["space_id"].(string)
	for _, legacy := range []bool{false, true} {
		name := strconv.FormatBool(legacy)
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			command := sessionCommand{
				Op: "attach_cooperative", Session: candidate[0].ID, Space: space, CWD: d.Workspace, Name: "Delivery test",
				Request: "attach-" + name, Registration: strings.Repeat("a", 64),
			}
			if legacy {
				command.Session = "cs_" + strings.Repeat("b", 32)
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
			question := fixture.post(token, Route("spaces", space, "questions"), "question-"+name, object{"text": "Which directory?"})
			reply := fixture.post(routerToken, Route("spaces", space, "messages", question["work_id"].(string), "replies"), "reply-"+name,
				object{"text": "Use the approved workspace."})
			messagePath := Route("spaces", space, "workers", member.ID, "messages")
			message := fixture.post(routerToken, messagePath, "send-"+name, object{"text": "New direct message"})
			replay := fixture.post(routerToken, messagePath, "send-"+name, object{"text": "New direct message"})
			if message["work_id"] != replay["work_id"] {
				t.Fatal("sending a repeated request created a second message")
			}
			dispatch := func(request string) string {
				return fixture.post(routerToken, Route("spaces", space, "tasks"), request+"-"+name,
					object{"worker_id": member.ID, "instruction": "Check the project", "scope": fixture.scope})["task_id"].(string)
			}
			_, cancelled := dispatch("dispatch"), dispatch("cancelled")
			fixture.post(routerToken, Route("spaces", space, "tasks", cancelled, "cancel"), "cancel-"+name, object{"reason": "No longer needed"})
			var prompts []string
			queue := func(_ context.Context, target, prompt string) error {
				if target != thread {
					t.Fatalf("delivery targeted %s", target)
				}
				prompts = append(prompts, prompt)
				return nil
			}
			flush := func(queue func(context.Context, string, string) error) error {
				return d.deliverCooperativePage(ctx, queue, func() { t.Error("unexpected ambiguous delivery") })
			}
			if legacy {
				if err := flush(queue); err != nil || len(prompts) != 0 {
					t.Fatalf("unlinked legacy binding received %v, %v", prompts, err)
				}
				command.Op, command.NativeThread = "link_codex_thread", thread
				if _, err := d.coop(ctx, command); err != nil {
					t.Fatal(err)
				}
			}
			if err := flush(func(context.Context, string, string) error { return host.ErrUnavailable }); !errors.Is(err, host.ErrUnavailable) {
				t.Fatalf("unstarted delivery returned %v", err)
			}
			for range 2 {
				if err := flush(queue); err != nil {
					t.Fatal(err)
				}
			}
			if len(prompts) != 1 || !strings.Contains(prompts[0], "connie inbox --session "+member.Session) ||
				strings.Contains(prompts[0], "New direct message") || strings.Contains(prompts[0], "Use the approved workspace.") {
				t.Fatalf("unexpected prompts: %v", prompts)
			}
			var inbox struct{ Items []cooperativeInboxItem }
			path := Route("spaces", space, "workers", member.ID, "inbox")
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
			if !legacy {
				fixture.post(token, Route("spaces", space, "workers", member.ID, "detach"), "detach-original", object{})
			}
		})
	}
}
