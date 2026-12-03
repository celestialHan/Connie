package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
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

func TestNewCooperativeMemberNotifiesRouterInBackground(t *testing.T) {
	ctx := t.Context()
	h := &replyTestHost{Host: host.New(ctx, "", "", "app-server", true)}
	f := newRecoveryFixture(t, h)
	d := f.d
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	space := f.post("user-test", collabclient.Route("spaces"), "join-project", object{"goal": "Join test"})["space_id"].(string)
	candidate := agentadapter.Candidate{
		ID: "cs_" + strings.Repeat("a", 64), Tool: "claude_code", Name: "legacy directory name",
		CWD: home, Title: "协作会话「接入」",
	}
	member, err := d.attachLocalSession(ctx, home, space, candidate)
	if err != nil || member.Eligible {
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
	if !ok || json.Unmarshal([]byte(payload), &info) != nil || len(info) != 4 ||
		info["session_name"] != candidate.Title || info["tool"] != candidate.Tool ||
		info["worker_id"] != logicalMember || info["execution_eligible"] != false || strings.Contains(h.text, candidate.CWD) {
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

func TestAttachExistingAgentUsesCooperativeRegistration(t *testing.T) {
	f := newRecoveryFixture(t, host.New(t.Context(), "", "", "app-server", true))
	d := f.d
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	newSpace := func(request string) string {
		t.Helper()
		return f.post("user-test", collabclient.Route("spaces"), request, object{"goal": "Session picker"})["space_id"].(string)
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
		eligible      bool
	}{
		{"c", "claude_code", d.Workspace, true},
		{"a", "trae", d.Workspace, true},
		{"b", "codex", home, false},
	} {
		candidate := agentadapter.Candidate{ID: "cs_" + strings.Repeat(test.id, 64), Tool: test.tool, Name: test.tool, CWD: test.cwd}
		member, err := d.attachLocalSession(t.Context(), home, space, candidate)
		if err != nil || member.Tool != test.tool || member.Eligible != test.eligible || member.Mode != "cooperative" {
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
		if !test.eligible {
			continue
		}
		binding := localstore.Binding{}
		if err := privatefs.ReadJSON(filepath.Join(home, "sessions", d.ID, candidate.ID, "binding.json"), &binding); err != nil {
			t.Fatal(err)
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
