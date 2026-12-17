package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
	"connie/internal/pkg/privatefs"
)

func discoverableClaudeSession(t *testing.T) (string, agentadapter.Candidate) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("TRAECLI_HOME", filepath.Join(home, ".trae"))
	dir := filepath.Join(home, ".claude", "projects", "stored-project")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const native = "01900000-0000-4000-a000-000012345678"
	const title = "Prepare the release plan"
	row, err := json.Marshal(object{"type": "user", "sessionId": native, "cwd": home,
		"message": object{"content": title}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, native+".jsonl"), append(row, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	id, tool := agentadapter.FromEnvironment(func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return native
		}
		return ""
	})
	return home, agentadapter.Candidate{ID: id, Tool: tool, Name: tool, CWD: home, Title: title}
}

func checkSessionAvailability(t *testing.T, d *Daemon, home, space, id, want string) {
	t.Helper()
	value, status := d.localSessions(t.Context(), home, sessionCommand{Op: "list_local_sessions", Space: space})
	if status != http.StatusOK {
		t.Fatalf("list local sessions: %d, %v", status, value)
	}
	items := value.(object)["items"].([]localSessionItem)
	if len(items) != 1 || items[0].ID != id || items[0].Availability != want {
		t.Fatalf("list local sessions: %+v, want %s with availability %s", items, id, want)
	}
}

func TestListLocalSessionsReportsBindingAvailability(t *testing.T) {
	home, candidate := discoverableClaudeSession(t)
	d := &Daemon{ID: "daemon-a"}
	d.ready.Store(true)
	checkSessionAvailability(t, d, home, "current", candidate.ID, "available")
	if _, err := os.Stat(filepath.Join(home, "sessions")); !os.IsNotExist(err) {
		t.Fatalf("listing an unbound session should leave the binding directory absent: %v", err)
	}
	dir := filepath.Join(home, "sessions", d.ID, candidate.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "binding.json")
	checkSessionAvailability(t, d, home, "current", candidate.ID, "available")
	if _, err := os.Stat(filepath.Join(dir, "lock")); !os.IsNotExist(err) {
		t.Fatalf("listing a session with an empty binding directory created a lock: %v", err)
	}
	for _, test := range []struct{ state, space, want string }{
		{"attached", "current", "attached_to_current"},
		{"pending_attach", "current", "available"},
		{"detaching", "current", "attached_to_current"},
		{"attached", "other", "bound_to_other"},
		{"pending_attach", "other", "bound_to_other"},
		{"detached", "other", "available"},
	} {
		t.Run(test.state+"/"+test.space, func(t *testing.T) {
			binding := localstore.Binding{Session: candidate.ID, Space: test.space, State: test.state,
				Mode: "cooperative", Tool: candidate.Tool, CWD: home}
			if err := privatefs.WriteJSON(path, binding); err != nil {
				t.Fatal(err)
			}
			checkSessionAvailability(t, d, home, "current", candidate.ID, test.want)
			if _, err := os.Stat(filepath.Join(dir, "lock")); !os.IsNotExist(err) {
				t.Fatalf("listing a session with binding.json created a lock: %v", err)
			}
		})
	}
}

func TestListLocalSessionsAllowsRetryAfterFailedRegistration(t *testing.T) {
	home, candidate := discoverableClaudeSession(t)
	requests := 0
	d := &Daemon{ID: "daemon-a", Store: setupStore(t), HTTP: localTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost || r.URL.Path != collabclient.Route("spaces", "current", "cooperative-registrations") {
			t.Errorf("unexpected server request: %s %s", r.Method, r.URL.Path)
		}
		http.Error(w, "registration unavailable", http.StatusServiceUnavailable)
	}))}
	d.ready.Store(true)
	if _, err := d.attachLocalSession(t.Context(), home, "current", candidate); err == nil {
		t.Fatal("expected registration to fail")
	}
	binding, err := localstore.ReadBinding(home, d.ID, candidate.ID)
	if err != nil || binding.State != "pending_attach" || binding.Space != "current" {
		t.Fatalf("binding after failed registration: %+v, %v", binding, err)
	}
	checkSessionAvailability(t, d, home, "current", candidate.ID, "available")
	checkSessionAvailability(t, d, home, "other", candidate.ID, "bound_to_other")
	if requests != 1 {
		t.Fatalf("expected one registration request and no list status requests, got %d", requests)
	}
}

func TestDaemonServerIntegrationListLocalSessionsAllowsReattachAfterWorkerDeletion(t *testing.T) {
	for _, destination := range []string{"original_project", "another_project"} {
		t.Run(destination, func(t *testing.T) {
			f := newRecoveryFixture(t, host.New(t.Context(), "", "", "app-server", true))
			d := f.d
			home, candidate := discoverableClaudeSession(t)
			space := f.post("user-test", collabclient.Route("spaces"), "project-a", object{"name": "Original project"})["space_id"].(string)
			other := f.post("user-test", collabclient.Route("spaces"), "project-b", object{"name": "Another project"})["space_id"].(string)
			if err := d.Cycle(t.Context()); err != nil {
				t.Fatal(err)
			}
			member, err := d.attachLocalSession(t.Context(), home, space, candidate)
			if err != nil {
				t.Fatalf("initial attach: %v", err)
			}
			checkSessionAvailability(t, d, home, space, candidate.ID, "attached_to_current")
			checkSessionAvailability(t, d, home, other, candidate.ID, "bound_to_other")

			// This route shares the workbench's delete handler without requiring a loopback Origin.
			f.post("user-test", collabclient.Route("spaces", space, "workers", member.ID, "delete"), "remove-worker", object{})
			path := filepath.Join(home, "sessions", d.ID, candidate.ID, "binding.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var binding localstore.Binding
			if err := json.Unmarshal(before, &binding); err != nil || binding.State != "attached" || binding.Space != space {
				t.Fatalf("local binding after deletion: %+v, %v", binding, err)
			}
			transport := d.HTTP
			statusRequests := 0
			d.HTTP = localTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				statusRequests++
				if r.URL.Path != collabclient.Route("spaces", space, "cooperative-membership") {
					t.Errorf("unexpected status request: %s", r.URL.Path)
				}
				http.Error(w, "status unavailable", http.StatusServiceUnavailable)
			}))
			checkSessionAvailability(t, d, home, space, candidate.ID, "attached_to_current")
			checkSessionAvailability(t, d, home, other, candidate.ID, "bound_to_other")
			d.HTTP = transport
			if statusRequests != 2 {
				t.Fatalf("expected two failed status requests, got %d", statusRequests)
			}

			checkSessionAvailability(t, d, home, space, candidate.ID, "available")
			checkSessionAvailability(t, d, home, other, candidate.ID, "available")
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("listing changed binding.json: %v", err)
			}
			target := space
			if destination == "another_project" {
				target = other
				binding.State = "detaching"
				if err := privatefs.WriteJSON(path, binding); err != nil {
					t.Fatal(err)
				}
				checkSessionAvailability(t, d, home, other, candidate.ID, "available")
			}
			again, err := d.attachLocalSession(t.Context(), home, target, candidate)
			if err != nil || again.Space != target || again.State != "attached" {
				t.Fatalf("reattach to %s: %+v, %v", target, again, err)
			}
		})
	}
}

func TestDaemonServerIntegrationNewCooperativeMemberNotifiesRouterInBackground(t *testing.T) {
	ctx := t.Context()
	h := &replyTestHost{Host: host.New(ctx, "", "", "app-server", true)}
	f := newRecoveryFixture(t, h)
	d := f.d
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	space := f.post("user-test", collabclient.Route("spaces"), "join-project", object{"name": "Join test"})["space_id"].(string)
	candidate := agentadapter.Candidate{
		ID: "cs_" + strings.Repeat("a", 64), Tool: "claude_code", Name: "legacy directory name",
		CWD: home, Title: "协作会话「接入」",
	}
	member, err := d.attachLocalSession(ctx, home, space, candidate)
	if err != nil {
		t.Fatalf("register the out-of-scope member: %+v, %v", member, err)
	}
	logicalMember := member.ID
	for range 2 {
		if _, err := d.attachLocalSession(ctx, home, space, candidate); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	router, found, err := d.get(localstore.Router, space)
	if err != nil || !found || h.spec.Session != router.Session || h.spec.Space != space ||
		h.spec.Claim != router.Claim || h.spec.ReplyMessageID != "" {
		t.Fatalf("did not deliver a private Router input: %+v, %+v, %v", h.spec, router, err)
	}
	_, payload, ok := strings.Cut(h.text, "\n")
	var info object
	if !ok || json.Unmarshal([]byte(payload), &info) != nil || len(info) != 3 ||
		info["session_name"] != candidate.Title || info["tool"] != candidate.Tool ||
		info["worker_id"] != logicalMember || strings.Contains(h.text, candidate.CWD) {
		t.Fatalf("incorrect notification metadata: %q", h.text)
	}
	var delivered work
	err = d.Store.Transaction(func(tx *localstore.Tx) error {
		_, err := tx.Get(localstore.Inbox, h.spec.Work, &delivered)
		return err
	})
	if err != nil || delivered.Kind != "worker_joined" || delivered.Delivery != "delivered" {
		t.Fatalf("worker notification receipt: %+v, %v", delivered, err)
	}
	token, err := d.role(ctx, object{"role": "router", "space_id": space, "claim_id": router.Claim})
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
		if err := d.asRole(ctx, role, http.MethodGet, collabclient.Route("spaces", space, "log"), "", nil, &log); err != nil {
			t.Fatal(err)
		}
		joins, receipts := 0, 0
		for _, entry := range log.Items {
			if entry.Kind == "worker_joined" {
				joins++
			}
			if entry.Kind == "delivery_receipt" && entry.Data["delivery_id"] == h.spec.Work {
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
	h.text = ""
	if err := d.Cycle(ctx); err != nil || h.text != "" {
		t.Fatalf("notification was redelivered: %q, %v", h.text, err)
	}
}

func TestDaemonServerIntegrationAttachExistingAgentUsesCooperativeRegistration(t *testing.T) {
	f := newRecoveryFixture(t, host.New(t.Context(), "", "", "app-server", true))
	d := f.d
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	newSpace := func(request string) string {
		t.Helper()
		return f.post("user-test", collabclient.Route("spaces"), request, object{"name": "Session picker"})["space_id"].(string)
	}
	space, otherSpace := newSpace("project-a"), newSpace("project-b")
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	router, found, err := d.get(localstore.Router, space)
	if err != nil || !found {
		t.Fatalf("Router not ready: %+v, %v", router, err)
	}
	routerToken, err := d.role(t.Context(), object{"role": "router", "space_id": space, "claim_id": router.Claim})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		id, tool, cwd string
	}{
		{"c", "claude_code", d.Workspace},
		{"a", "trae", d.Workspace},
		{"b", "codex", home},
	} {
		candidate := agentadapter.Candidate{ID: "cs_" + strings.Repeat(test.id, 64), Tool: test.tool, Name: test.tool, CWD: test.cwd}
		member, err := d.attachLocalSession(t.Context(), home, space, candidate)
		if err != nil || member.Tool != test.tool || member.Mode != "cooperative" {
			t.Fatalf("attach %s: %+v, %v", test.tool, member, err)
		}
		for _, title := range []string{"整理「会话」：" + test.tool, "新的标题 / " + test.tool, "整理「会话」：" + test.tool} {
			candidate.Title = title
			again, err := d.attachLocalSession(t.Context(), home, space, candidate)
			if err != nil || again.ID != member.ID || again.Epoch != member.Epoch {
				t.Fatalf("repeat attachment of %s: %+v, %v", test.tool, again, err)
			}
			type workerName struct {
				ID   string `json:"worker_id"`
				Name string `json:"session_name"`
			}
			var list struct{ Workers []workerName }
			if err := d.asRole(t.Context(), "user-test", http.MethodGet, "/v1/collab/workbench/spaces/"+space+"/workers", "", nil, &list); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(list.Workers, workerName{ID: member.ID, Name: title}) {
				t.Fatalf("worker %s missing title %q: %+v", member.ID, title, list.Workers)
			}
		}
		if _, err := d.attachLocalSession(t.Context(), home, otherSpace, candidate); !errors.Is(err, host.ErrBusy) {
			t.Fatalf("session in an active binding changed projects: %v", err)
		}
		binding := localstore.Binding{}
		if err := privatefs.ReadJSON(filepath.Join(home, "sessions", d.ID, candidate.ID, "binding.json"), &binding); err != nil {
			t.Fatal(err)
		}
		if binding.GuidancePending != (test.tool != "codex") {
			t.Fatalf("unexpected pull onboarding for %s", test.tool)
		}
		task := f.post(routerToken, collabclient.Route("spaces", space, "tasks"), "dispatch-"+test.tool,
			object{"worker_id": member.ID, "instruction": "Answer with one sentence", "scope": f.scope})["task_id"].(string)
		command := sessionCommand{Op: "claim_cooperative", Session: member.Session, Space: space, Task: task, Request: "claim",
			Epoch: strconv.FormatInt(member.Epoch, 10), Registration: binding.Registration}
		value, err := d.coop(t.Context(), command)
		if err != nil {
			t.Fatalf("%s claim: %v", test.tool, err)
		}
		claim := value.(work)
		command.Op, command.Request = "task_credential", claim.Claim
		value, err = d.coop(t.Context(), command)
		if err != nil {
			t.Fatalf("%s report credential: %v", test.tool, err)
		}
		f.post(value.(credential).Token, collabclient.Route("spaces", space, "tasks", task, "reports"), "result", object{
			"kind": "result", "seq": 1, "summary": "completed by " + test.tool,
			"evidence": object{"source": "self_report", "work_finished": true, "state": "succeeded", "task_id": task,
				"claim_id": claim.Claim, "session_id": member.Session, "membership_epoch": member.Epoch},
		})
		var result struct{ Result struct{ Summary string } }
		if err := d.asRole(t.Context(), "user-test", http.MethodGet, collabclient.Route("spaces", space, "tasks", task), "", nil, &result); err != nil ||
			result.Result.Summary != "completed by "+test.tool {
			t.Fatalf("%s result: %+v, %v", test.tool, result, err)
		}
	}
}
