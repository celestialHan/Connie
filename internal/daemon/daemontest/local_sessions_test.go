package daemontest

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/ipc"
	"connie/internal/serverapi"
)

func TestIntegrationListLocalSessionsAllowsReattachAfterWorkerDeletion(t *testing.T) {
	for _, destination := range []string{"original_project", "another_project"} {
		t.Run(destination, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				home, candidate := DiscoverableClaudeSession(t)
				f := openProject(t, home, nil)
				d := f.Daemon
				checkAvailability := func(space, want string) {
					t.Helper()
					items, err := d.Team.ListLocalSessions(t.Context(), space)
					if err != nil {
						t.Fatal(err)
					}
					if len(items) != 1 || items[0].ID != candidate.ID || items[0].Availability != want {
						t.Fatalf("sessions in %s: %+v, want %s with availability %s", space, items, candidate.ID, want)
					}
				}
				if err := d.notify(t.Context()); err != nil {
					t.Fatal(err)
				}
				space := f.Post("user-test", serverapi.Route("workbench", "spaces"), "project-a", object{"name": "Original project"})["space_id"].(string)
				other := f.Post("user-test", serverapi.Route("workbench", "spaces"), "project-b", object{"name": "Another project"})["space_id"].(string)
				if err := d.notify(t.Context()); err != nil {
					t.Fatal(err)
				}
				member, err := d.Team.AttachLocalSession(t.Context(), space, candidate.ID)
				if err != nil {
					t.Fatalf("initial attach: %v", err)
				}
				checkAvailability(space, "attached_to_current")
				checkAvailability(other, "bound_to_other")

				f.Post("user-test", serverapi.Route("workbench", "spaces", space, "workers", member.ID, "delete"), "remove-worker", object{})
				binding, err := d.Store.ReadBinding(home, d.ID, candidate.ID)
				if err != nil || binding.State != "attached" || binding.Space != space {
					t.Fatalf("local binding after deletion: %+v, %v", binding, err)
				}
				transport := d.HTTP
				statusRequests := 0
				d.HTTP = HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					statusRequests++
					if r.URL.Path != serverapi.Route("spaces", space, "cooperative-membership") {
						t.Errorf("unexpected status request: %s", r.URL.Path)
					}
					http.Error(w, "status unavailable", http.StatusServiceUnavailable)
				}))
				checkAvailability(space, "attached_to_current")
				checkAvailability(other, "bound_to_other")
				d.HTTP = transport
				if statusRequests != 2 {
					t.Fatalf("expected two failed status requests, got %d", statusRequests)
				}

				checkAvailability(space, "available")
				checkAvailability(other, "available")
				after, err := d.Store.ReadBinding(home, d.ID, candidate.ID)
				if err != nil || !reflect.DeepEqual(binding, after) {
					t.Fatalf("listing changed binding: %v", err)
				}
				target := space
				if destination == "another_project" {
					target = other
					binding.State = "detaching"
					if err := d.Store.SaveBinding(d.ID, binding); err != nil {
						t.Fatal(err)
					}
					checkAvailability(other, "available")
				}
				again, err := d.Team.AttachLocalSession(t.Context(), target, candidate.ID)
				if err != nil || again.Space != target || again.State != "attached" {
					t.Fatalf("reattach to %s: %+v, %v", target, again, err)
				}
			})
		})
	}
}

func TestIntegrationNewCooperativeMemberNotifiesRouterInBackground(t *testing.T) {
	synctest.Test(t, checkNewCooperativeMemberNotifiesRouterInBackground)
}

func checkNewCooperativeMemberNotifiesRouterInBackground(t *testing.T) {
	ctx := t.Context()
	h := &recordingHost{}
	home := sessionHome(t)
	candidate := writeSession(t, home, home, "claude_code", "协作会话「接入」")
	f := newProject(t, h.wrap)
	d := f.Daemon
	space := f.Post("user-test", serverapi.Route("workbench", "spaces"), "join-project", object{"name": "Join test"})["space_id"].(string)
	member, err := d.Team.AttachLocalSession(ctx, space, candidate.ID)
	if err != nil {
		t.Fatalf("register the out-of-scope member: %+v, %v", member, err)
	}
	logicalMember := member.ID
	for range 2 {
		if _, err := d.Team.AttachLocalSession(ctx, space, candidate.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.notify(ctx); err != nil {
		t.Fatal(err)
	}
	router, found, err := d.Store.GetExecution(store.Router, space)
	if err != nil || !found || h.Spec.Session != router.Session || h.Spec.Space != space ||
		h.Spec.Claim != router.Claim || h.Spec.ReplyMessageID != "" {
		t.Fatalf("did not deliver a private Router input: %+v, %+v, %v", h.Spec, router, err)
	}
	_, payload, ok := strings.Cut(h.Text, "\n")
	var info object
	if !ok || json.Unmarshal([]byte(payload), &info) != nil || len(info) != 3 ||
		info["session_name"] != candidate.Title || info["tool"] != candidate.AgentType ||
		info["worker_id"] != logicalMember || strings.Contains(h.Text, candidate.CWD) {
		t.Fatalf("incorrect notification metadata: %q", h.Text)
	}
	var delivered model.Event
	err = d.Store.Transaction(func(tx *store.Tx) error {
		_, err := tx.Get(store.Inbox, h.Spec.Work, &delivered)
		return err
	})
	if err != nil || delivered.Kind != "worker_joined" || delivered.Delivery != "delivered" ||
		delivered.Worker != logicalMember || delivered.SessionName != candidate.Title || delivered.Text != "" {
		t.Fatalf("worker notification receipt: %+v, %v", delivered, err)
	}
	token, err := d.Role(ctx, object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"user-test", token} {
		var log struct {
			Items []struct {
				Kind string
				Data object
			}
		}
		route := serverapi.Route("spaces", space, "log")
		if role == "user-test" {
			route = serverapi.Route("workbench", "spaces", space, "log")
		}
		if err := d.AsRole(ctx, role, http.MethodGet, route, "", nil, &log); err != nil {
			t.Fatal(err)
		}
		joins, receipts := 0, 0
		for _, entry := range log.Items {
			if entry.Kind == "worker_joined" {
				joins++
			}
			if entry.Kind == "delivery_receipt" && entry.Data["delivery_id"] == h.Spec.Work {
				receipts++
			}
		}
		want := 1
		if role == "user-test" {
			want = 0
		}
		if joins != want || receipts != want {
			t.Fatalf("unexpected visibility or duplicate delivery: notices=%d receipts=%d want=%d", joins, receipts, want)
		}
	}
	h.Text = ""
	if err := d.notify(ctx); err != nil || h.Text != "" {
		t.Fatalf("notification was redelivered: %q, %v", h.Text, err)
	}

	f.Post("user-test", serverapi.Route("workbench", "spaces", space, "workers", logicalMember, "delete"), "remove-member", object{})
	if err := d.notify(ctx); err != nil {
		t.Fatal(err)
	}
	if h.Spec.Session != router.Session || h.Spec.ReplyMessageID != "" || !strings.Contains(h.Text, logicalMember) ||
		!strings.Contains(h.Text, candidate.Title) || strings.Contains(h.Text, candidate.CWD) {
		t.Fatalf("incorrect Router removal notification: %q", h.Text)
	}
	var removed model.Event
	err = d.Store.Transaction(func(tx *store.Tx) error {
		_, err := tx.Get(store.Inbox, h.Spec.Work, &removed)
		return err
	})
	if err != nil || removed.Kind != "worker_removed" || removed.Delivery != "delivered" ||
		removed.Worker != logicalMember || removed.SessionName != candidate.Title || removed.Text != "" {
		t.Fatalf("removal notification receipt: %+v, %v", removed, err)
	}
}

func TestIntegrationAttachExistingAgentUsesCooperativeRegistration(t *testing.T) {
	synctest.Test(t, checkAttachExistingAgentUsesCooperativeRegistration)
}

func checkAttachExistingAgentUsesCooperativeRegistration(t *testing.T) {
	home := sessionHome(t)
	f := newProject(t, nil)
	d := f.Daemon
	newSpace := func(request string) string {
		t.Helper()
		return f.Post("user-test", serverapi.Route("workbench", "spaces"), request, object{"name": "Session picker"})["space_id"].(string)
	}
	space, otherSpace := newSpace("project-a"), newSpace("project-b")
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	router, found, err := d.Store.GetExecution(store.Router, space)
	if err != nil || !found {
		t.Fatalf("Router not ready: %+v, %v", router, err)
	}
	routerToken, err := d.Role(t.Context(), object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		agentType, cwd string
	}{
		{"claude_code", d.Workspace},
		{"trae", d.Workspace},
		{"codex", home},
	} {
		candidate := writeSession(t, home, test.cwd, test.agentType, "")
		member, err := d.Team.AttachLocalSession(t.Context(), space, candidate.ID)
		if err != nil || member.Session != candidate.ID {
			t.Fatalf("attach %s: %+v, %v", test.agentType, member, err)
		}
		for _, title := range []string{"整理「会话」：" + test.agentType, "新的标题 / " + test.agentType, "整理「会话」：" + test.agentType} {
			writeSession(t, home, test.cwd, test.agentType, title)
			again, err := d.Team.AttachLocalSession(t.Context(), space, candidate.ID)
			if err != nil || again.ID != member.ID || again.Epoch != member.Epoch {
				t.Fatalf("repeat attachment of %s: %+v, %v", test.agentType, again, err)
			}
			type workerName struct {
				ID   string `json:"worker_id"`
				Name string `json:"session_name"`
			}
			var list struct{ Workers []workerName }
			if err := d.AsRole(t.Context(), "user-test", http.MethodGet, "/v1/collab/workbench/spaces/"+space+"/workers", "", nil, &list); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(list.Workers, workerName{ID: member.ID, Name: title}) {
				t.Fatalf("worker %s missing title %q: %+v", member.ID, title, list.Workers)
			}
		}
		if _, err := d.Team.AttachLocalSession(t.Context(), otherSpace, candidate.ID); !errors.Is(err, runtime.ErrBusy) {
			t.Fatalf("session in an active binding changed projects: %v", err)
		}
		binding, err := d.Store.ReadBinding(home, d.ID, candidate.ID)
		if err != nil {
			t.Fatal(err)
		}
		if binding.AgentType != test.agentType || binding.Mode != "cooperative" {
			t.Fatalf("unexpected binding: %s, %s", binding.AgentType, binding.Mode)
		}
		if binding.GuidancePending != (test.agentType != "codex") {
			t.Fatalf("unexpected pull onboarding for %s", test.agentType)
		}
		task := f.Post(routerToken, serverapi.Route("spaces", space, "tasks"), "dispatch-"+test.agentType,
			object{"worker_id": member.ID, "instruction": "Answer with one sentence", "scope": f.Scope})["task_id"].(string)
		// A session attached from the workbench can claim and report via CLI
		// without exposing registration material or a task credential.
		for _, r := range []ipc.SessionRequest{
			{Operation: "claim", Task: task, RequestID: "claim"},
			{Operation: "report", Kind: "result", Summary: "completed by " + test.agentType, RequestID: "result"},
		} {
			r.Origin, r.Session = d.HTTP.Origin(), member.Session
			raw, err := json.Marshal(object{"op": "session", "request": r})
			if err != nil {
				t.Fatal(err)
			}
			if out, status := d.Dispatcher.DispatchIPC(t.Context(), raw); status != 200 {
				t.Fatalf("%s %s: HTTP %d %v", test.agentType, r.Operation, status, out)
			}
		}
		var result struct{ Result struct{ Summary string } }
		if err := d.AsRole(t.Context(), "user-test", http.MethodGet, serverapi.Route("workbench", "spaces", space, "tasks", task), "", nil, &result); err != nil ||
			result.Result.Summary != "completed by "+test.agentType {
			t.Fatalf("%s result: %+v, %v", test.agentType, result, err)
		}
	}
}
