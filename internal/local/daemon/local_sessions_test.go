package daemon

import (
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
	"connie/internal/pkg/privatefs"
)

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
		again, err := d.attachLocalSession(t.Context(), home, space, candidate)
		if err != nil || again.ID != member.ID || again.Epoch != member.Epoch {
			t.Fatalf("repeat attachment of %s: %+v, %v", test.tool, again, err)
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
