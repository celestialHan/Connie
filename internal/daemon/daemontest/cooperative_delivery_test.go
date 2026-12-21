package daemontest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"connie/internal/daemon/engine"
	"connie/internal/daemon/inbox"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/infra/slogx"
	"connie/internal/serverapi"
)

type recordingDelivery struct {
	runtime.Service
	send func(ctx context.Context, thread, prompt string) error
}

func (d *recordingDelivery) SendReminder(ctx context.Context, target runtime.ReminderTarget, prompt string) error {
	return d.send(ctx, target.Thread, prompt)
}

func TestIntegrationCooperativeInboxDeliversToOriginalCodexThread(t *testing.T) {
	synctest.Test(t, checkCooperativeInboxDeliversToOriginalCodexThread)
}

func checkCooperativeInboxDeliversToOriginalCodexThread(t *testing.T) {
	ctx := t.Context()
	userHome := t.TempDir()
	home := filepath.Join(userHome, "codex-home")
	t.Setenv("HOME", userHome)
	t.Setenv("CODEX_HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("TRAECLI_HOME", "")
	var retried atomic.Bool
	var logs strings.Builder
	delivery := &recordingDelivery{Service: runtime.Local(), send: func(ctx context.Context, thread, prompt string) error {
		t.Error("unexpected reminder before sending a message")
		return runtime.ErrUnavailable
	}}
	configure := func(cfg *engine.Config) {
		cfg.NewInbox = func(opts inbox.Config) inbox.Service {
			opts.Logger = slogx.NewJSONLogger(&logs)
			opts.Runtime = delivery
			opts.Retry = func() { retried.Store(true) }
			return inbox.New(opts)
		}
	}
	f := newProject(t, nil, configure)
	d := f.Daemon
	const thread = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	rollout := filepath.Join(home, "sessions", "2026", "12", "02", "rollout-"+thread+".jsonl")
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
	space := f.Post("user-test", serverapi.Route("workbench", "spaces"), "delivery-project", object{"name": "Deliver messages"})["space_id"].(string)
	candidate, err := d.Team.ListLocalSessions(ctx, space)
	if err != nil || len(candidate) != 1 {
		t.Fatalf("expected one Codex candidate, got %v: %v", candidate, err)
	}
	member, err := d.Team.AttachLocalSession(ctx, space, candidate[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.notify(ctx); err != nil {
		t.Fatal(err)
	}
	router, found, err := d.Store.GetExecution(store.Router, space)
	if err != nil || !found {
		t.Fatalf("Router not ready: %v", err)
	}
	routerToken, err := d.Role(ctx, object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	token := cooperativeGrant(t, d, member.Session, false, false).Token
	question := f.Post(token, serverapi.Route("spaces", space, "router", "messages"), "question", object{"text": "Which directory?"})
	messagePath := serverapi.Route("spaces", space, "workers", member.ID, "messages")
	reply := f.Post(routerToken, messagePath, "reply", object{"text": "Use the approved workspace.", "item_id": question["work_id"]})
	message := f.Post(routerToken, messagePath, "send", object{"text": "New direct message"})
	replay := f.Post(routerToken, messagePath, "send", object{"text": "New direct message"})
	if message["work_id"] != replay["work_id"] {
		t.Fatal("sending a repeated request created a second message")
	}
	dispatch := func(request string) string {
		return f.Post(routerToken, serverapi.Route("spaces", space, "tasks"), request,
			object{"worker_id": member.ID, "instruction": "Check the project", "scope": f.Scope})["task_id"].(string)
	}
	_, cancelled := dispatch("dispatch"), dispatch("cancelled")
	f.Post(routerToken, serverapi.Route("spaces", space, "tasks", cancelled, "cancel"), "cancel", object{"reason": "No longer needed"})
	var prompts []string
	queue := func(ctx context.Context, target, prompt string) error {
		if target != thread {
			t.Errorf("delivery targeted %s", target)
		}
		prompts = append(prompts, prompt)
		return nil
	}
	if !runtime.Local().GetAgentTypeInfo(candidate[0].AgentType).SupportsReminder {
		t.Fatalf("missing reminder provider for %s", candidate[0].AgentType)
	}
	path := serverapi.Route("spaces", space, "workers", member.ID, "inbox")
	var reads int
	d.HTTP = HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path && r.URL.Query().Get("view") == "summary" {
			// Check the persisted notification before the member reads the body.
			rows, err := d.Store.PendingInbox()
			if err != nil {
				t.Error(err)
			}
			for _, row := range rows {
				var item model.Event
				if err := json.Unmarshal(row.JSON, &item); err != nil {
					t.Error(err)
					continue
				}
				if item.Space == space && item.Kind == team.CooperativeNotice &&
					(item.Text != "" || item.TaskData.ID != "" || item.InboxWorker != member.ID || item.InboxEpoch != member.Epoch) {
					t.Error("incorrect cooperative notice")
				}
			}
			reads++
			if r.Header.Get("Authorization") == "Bearer "+d.Token {
				t.Error("daemon credential used for worker inbox")
			}
		}
		f.API.ServeHTTP(w, r)
	}))
	flush := func(queue func(ctx context.Context, thread, prompt string) error) error {
		// Use the engine's normal receive path, including after a restart.
		retried.Store(false)
		delivery.send = queue
		return d.notify(ctx)
	}
	for _, reason := range []error{runtime.ErrBusy, runtime.ErrUnavailable} {
		if err := flush(func(ctx context.Context, thread, prompt string) error { return reason }); err != nil || !retried.Load() {
			t.Fatalf("unstarted delivery (%v) returned %v", reason, err)
		}
	}
	for range 2 {
		if err := flush(queue); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 3 {
		t.Fatalf("expected one inbox read per attempt and none while idle, got %d", reads)
	}
	if len(prompts) != 1 || !strings.Contains(prompts[0], "session="+member.Session) ||
		!strings.Contains(prompts[0], "cooperative Worker "+member.ID) ||
		!strings.Contains(prompts[0], "connie skill show") || strings.Contains(prompts[0], "--ack") ||
		strings.Contains(prompts[0], blanketAuthorization) {
		t.Fatalf("unexpected prompts: %v", prompts)
	}
	if !strings.Contains(prompts[0], "4 unread. Read with connie inbox --session "+member.Session+".") || strings.Contains(prompts[0], "Use the approved workspace.") || strings.Contains(prompts[0], "Check the project") {
		t.Fatalf("expected one body-free reminder: %q", prompts[0])
	}
	var page struct {
		Items []struct {
			Data struct {
				State string `json:"delivery_state"`
			}
		}
	}
	if err := d.AsRole(ctx, token, http.MethodGet, path, "", nil, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 5 || page.Items[0].Data.State != "queued" {
		t.Fatalf("Codex queue acceptance must not ACK the reply: %+v", page.Items)
	}
	var detail struct{ Data struct{ Text string } }
	if err := d.AsRole(ctx, token, http.MethodGet, path+"/"+reply["work_id"].(string), "", nil, &detail); err != nil ||
		detail.Data.Text != "Use the approved workspace." {
		t.Fatalf("reply is missing from the Worker inbox: %+v, %v", detail, err)
	}
	readAll := func() {
		t.Helper()
		var unread struct {
			Items []struct {
				Data struct {
					ID string `json:"work_id"`
				}
			}
		}
		if err := d.AsRole(ctx, token, http.MethodGet, path+"?view=unread", "", nil, &unread); err != nil {
			t.Fatal(err)
		}
		for _, item := range unread.Items {
			f.Post(token, path+"/"+item.Data.ID+"/ack", "inbox:"+item.Data.ID, object{})
		}
	}
	dispatch("task-only")
	if err := flush(queue); err != nil || len(prompts) != 1 {
		t.Fatalf("duplicate outstanding reminder %v: %v", prompts, err)
	}
	readAll()
	f.Post(routerToken, messagePath, "before-large", object{"text": "Before the large message"})
	f.Post(routerToken, messagePath, "large", object{"text": "Large message starts here. " + strings.Repeat("协", 45000)})
	f.Post(routerToken, messagePath, "after-large", object{"text": "After the large message"})
	for range 2 {
		if err := flush(queue); err != nil {
			t.Fatal(err)
		}
	}
	if len(prompts) != 2 || !strings.Contains(prompts[1], "3 unread") || strings.Contains(prompts[1], "large message") || len(prompts[1]) > 1024 {
		t.Fatalf("expected one compact reminder: %v", prompts)
	}
	readAll()
	cancelOnly := dispatch("cancel-only")
	f.Post(routerToken, serverapi.Route("spaces", space, "tasks", cancelOnly, "cancel"), "cancel-only-reason", object{"reason": "Stop this task"})
	if err := flush(queue); err != nil || len(prompts) != 3 || !strings.Contains(prompts[2], "1 unread") || strings.Contains(prompts[2], "Stop this task") {
		t.Fatalf("only the cancellation should be unread: %v %v", prompts, err)
	}
	readAll()

	f.Post(routerToken, messagePath, "ambiguous", object{"text": "Do not duplicate"})
	if err := flush(func(ctx context.Context, thread, prompt string) error { return runtime.ErrUnavailable }); err != nil || !retried.Load() {
		t.Fatalf("delivery before restart: %v", err)
	}
	// The failed handoff must survive both a completed scan and a new engine.
	d.stop()
	synctest.Wait()
	d = newTestEngine(t, d.Home, d.Store, d.HTTP, nil, configure)
	attempts := 0
	unknown := func(ctx context.Context, thread, prompt string) error {
		attempts++
		return errors.New("queue result lost")
	}
	if err := flush(unknown); err != nil {
		t.Fatal(err)
	}
	if err := flush(unknown); err != nil {
		t.Fatal(err)
	}
	unconfirmed := strings.Count(logs.String(), `"event":"cooperative.delivery_unconfirmed"`)
	if attempts != 1 || unconfirmed != 1 {
		t.Fatalf("ambiguous queue: attempts=%d warnings=%d", attempts, unconfirmed)
	}
}
