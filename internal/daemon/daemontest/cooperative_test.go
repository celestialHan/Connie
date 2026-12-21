package daemontest

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/serverapi"
)

func TestIntegrationCooperativeDaemonAgainstServer(t *testing.T) {
	synctest.Test(t, checkCooperativeDaemonAgainstServer)
}

func checkCooperativeDaemonAgainstServer(t *testing.T) {
	recorded := &recordingHost{}
	f := openProject(t, t.TempDir(), recorded.wrap)
	d := f.Daemon
	home, scope := d.Workspace, f.Scope
	daemonToken := d.Token
	service := d.Team
	f.Post(daemonToken, d.Path()+"/capabilities", "declare", object{"capabilities": object{"http_fallback": true, "tools": []string{"codex"}, "bind_existing": true, "input_busy": true, "exclusive_turn": true}})
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	reg := model.Registration{SessionRef: model.SessionRef{Origin: d.HTTP.Origin(), Session: "cs_review"},
		CWD: home, Name: "Review", RequestID: "review-create"}
	member, err := service.StartProject(t.Context(), reg, "test goal")
	if err != nil {
		t.Fatal(err)
	}
	space := member.Space
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, found, err := d.Store.GetExecution(store.Router, space)
	if err != nil || !found || first.State != "running" || first.Claim == "" {
		t.Fatalf("Router did not start: %+v %t %v", first, found, err)
	}
	router, err := d.Role(t.Context(), object{"role": "router", "space_id": space, "claim_id": first.Claim})
	if err != nil {
		t.Fatal(err)
	}
	base := serverapi.Route("spaces", space)
	f.Post(router, base+"/decisions", "review-decision", object{"question": "Ready to review?"})
	task := f.Post(router, base+"/tasks", "review-task", object{"worker_id": member.Worker, "instruction": "Review", "scope": scope})["task_id"].(string)
	caller := team.LocalCaller(model.SessionRef{Origin: d.HTTP.Origin(), Space: space, Session: member.Session})
	original := cooperativeGrant(t, d, member.Session, false, false)
	testCooperativeConversation(t, d, member, original.Token, router)
	private := f.Post("user-test", serverapi.Route("workbench", "spaces", space, "workers", member.Worker, "messages"), "direct", object{"text": "private question"})
	raw, err := json.Marshal(object{"op": "session", "request": object{"operation": "send", "origin": d.HTTP.Origin(), "session_id": member.Session, "space_id": space, "target": "user", "text": "private answer", "reply_to": private["work_id"]}})
	if err != nil {
		t.Fatal(err)
	}
	out, status := d.Dispatcher.DispatchIPC(t.Context(), raw)
	receipt, ok := out.(*model.MessageReceipt)
	if !ok || status != 200 || receipt.Kind != "worker_reply" || receipt.Item != private["work_id"] || receipt.ReplyID == "" {
		t.Fatalf("private reply via session: %d %+v", status, out)
	}
	_, missingErr := service.ClaimTask(t.Context(), caller, "missing-task", "missing-request")
	var fault *serverapi.HTTPError
	if !errors.As(missingErr, &fault) || fault.Status != http.StatusNotFound || fault.Code != "not_found" || team.ClaimOutcome(missingErr) != "not_sent" {
		t.Fatalf("missing task preflight: %v", missingErr)
	}
	claimPath := serverapi.Route("spaces", space, "workers", member.Worker, "claims")
	d.HTTP = HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == claimPath && r.Header.Get("Authorization") == "Bearer "+original.Token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.API.ServeHTTP(w, r)
	}))
	claim, err := service.ClaimTask(t.Context(), caller, task, "review-claim")
	if err != nil {
		t.Fatal(err)
	}
	if claim.ExecutionMode != "cooperative" || claim.Task != task || claim.Session != member.Session || claim.Epoch != member.Epoch {
		t.Fatalf("claim fields: %+v", claim)
	}
	// The Server already committed the claim, but a proxy can replace the
	// replay response with a generic denial.
	d.HTTP = HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == claimPath {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("proxy access denied"))
			return
		}
		f.API.ServeHTTP(w, r)
	}))
	// Simulate losing the final local write after the Server accepted the claim.
	pending := readBinding(t, d, member.Session)
	pending.Task, pending.Claim = "", ""
	pending.PendingClaim, pending.ClaimRequest = task, "review-claim"
	if err := d.Store.SaveBinding(d.ID, pending); err != nil {
		t.Fatal(err)
	}
	_, replayErr := service.ClaimTask(t.Context(), caller, task, "new-attempt")
	if !errors.As(replayErr, &fault) || fault.Status != http.StatusForbidden || team.ClaimOutcome(replayErr) != "unknown" {
		t.Fatalf("proxy denial for committed claim: %v", replayErr)
	}
	d.HTTP = HTTP(f.API)
	if pending := readBinding(t, d, member.Session); pending.PendingClaim != task || pending.ClaimRequest != "review-claim" {
		t.Fatal("uncertain delivery lost the original claim request")
	}
	if reply, err := service.ClaimTask(t.Context(), caller, task, "retry"); err != nil || reply.Claim != claim.Claim {
		t.Fatalf("recover original claim: %v, %v", reply, err)
	}

	oldTask := cooperativeGrant(t, d, member.Session, true, false)
	oldMember := cooperativeGrant(t, d, member.Session, false, false)
	if oldMember.Token == original.Token || oldMember.Epoch != oldTask.Epoch {
		t.Fatal("claim did not renew the member credential")
	}
	f.restartServer()
	detachPath := serverapi.Route("spaces", space, "workers", member.Worker, "detach")
	if err := d.AsRole(t.Context(), oldMember.Token, http.MethodGet, serverapi.Route("spaces", space, "workers", member.Worker, "inbox"), "", nil, nil); err != nil {
		t.Fatalf("member credential lost on restart: %v", err)
	}
	binding := readBinding(t, d, member.Session)
	bad := binding
	bad.Epoch++
	if err := d.Store.SaveBinding(d.ID, bad); err != nil {
		t.Fatal(err)
	}
	if _, err := service.GetContext(t.Context(), caller); !errors.Is(err, runtime.ErrBinding) {
		t.Fatalf("wrong membership epoch rejection = %v", err)
	}
	if err := d.Store.SaveBinding(d.ID, binding); err != nil {
		t.Fatal(err)
	}
	fresh := cooperativeGrant(t, d, member.Session, false, true)
	if fresh.Token == oldMember.Token || fresh.Epoch != oldMember.Epoch || fresh.Epoch != scanEpoch(t, d) {
		t.Fatal("explicit refresh should replace only the token")
	}
	var detached object
	if err := d.AsRole(t.Context(), fresh.Token, http.MethodPost, detachPath, "review-detach", object{}, &detached); err != nil || detached["state"] != "detaching" {
		t.Fatalf("detach with renewed credential: %v, %v", detached, err)
	}

	freshTask := cooperativeGrant(t, d, member.Session, true, true)
	if freshTask.Token == oldTask.Token || freshTask.Epoch != fresh.Epoch {
		t.Fatal("task refresh did not issue a credential for the current server epoch")
	}
	ack := f.Post(freshTask.Token, base+"/tasks/"+task+"/reports", "review-result", object{
		"kind": "result", "seq": 1, "evidence": object{
			"source": "self_report", "task_id": task, "claim_id": claim.Claim, "session_id": member.Session,
			"membership_epoch": member.Epoch, "state": "succeeded", "work_finished": true,
		},
	})
	if ack["last_seq"] != float64(1) {
		t.Fatal(ack)
	}
	// A second member without an active claim detaches immediately after a restart.
	member, err = service.AttachSession(t.Context(), model.Registration{
		SessionRef: model.SessionRef{Origin: d.HTTP.Origin(), Space: space, Session: "cs_detach"},
		CWD:        home, Name: "Detach", RequestID: "attach-detach",
	})
	if err != nil {
		t.Fatal(err)
	}
	oldMember = cooperativeGrant(t, d, member.Session, false, false)
	f.restartServer()
	detachPath = serverapi.Route("spaces", space, "workers", member.Worker, "detach")
	if err := d.AsRole(t.Context(), oldMember.Token, http.MethodPost, detachPath, "idle-detach", object{}, &detached); err != nil || detached["state"] != "detached" {
		t.Fatalf("idle detach with pre-restart credential: %v, %v", detached, err)
	}
	inbox := serverapi.Route("spaces", space, "workers", member.Worker, "inbox")
	if err := d.AsRole(t.Context(), oldMember.Token, http.MethodGet, inbox, "", nil, nil); !errors.As(err, &fault) || fault.Status != http.StatusForbidden {
		t.Fatalf("detached membership retained inbox access: %v", err)
	}
}

func readBinding(t *testing.T, d *testEngine, session string) store.Binding {
	t.Helper()
	b, err := d.Store.ReadBinding(d.Home, d.ID, session)
	if err != nil || b.Worker == "" || b.Registration == "" {
		t.Fatalf("missing cooperative binding for %s: %v", session, err)
	}
	return b
}

// Read the grant through the Daemon client to exercise Server operations
// that deliberately have no public Team command, including revoked tokens.
func cooperativeGrant(t *testing.T, d *testEngine, session string, task, refresh bool) auth.Credential {
	t.Helper()
	b := readBinding(t, d, session)
	fields := object{"role": "worker", "attach_mode": "cooperative", "space_id": b.Space, "session_id": b.Session,
		"membership_epoch": b.Epoch, "registration_hash": auth.Digest([]byte(b.Registration))}
	if task {
		fields["task_id"], fields["claim_id"] = b.Task, b.Claim
	}
	grant, err := d.RoleCredential(t.Context(), fields, refresh)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

func testCooperativeConversation(t *testing.T, d *testEngine, member *model.SessionBinding, token, routerToken string) {
	t.Helper()
	ctx := t.Context()
	var letter model.Event
	if err := d.AsRole(ctx, token, http.MethodPost, serverapi.Route("spaces", member.Space, "router", "messages"), "worker-letter", object{"text": "New letter"}, &letter); err != nil {
		t.Fatal(err)
	}
	if err := d.notify(ctx); err != nil {
		t.Fatal(err)
	}
	capture := d.Host.(*recordingHost)
	if capture.Spec.Work != letter.ID || capture.Spec.ReplyMessageID != "" ||
		!strings.Contains(capture.Text, "item="+letter.ID+" from=worker/"+member.Worker) || !strings.Contains(capture.Text, "via send") ||
		strings.Contains(capture.Text, "original conversation") {
		t.Fatalf("incorrect Worker conversation reminder: %+v %q", capture.Spec, capture.Text)
	}
	if err := d.AsRole(ctx, routerToken, http.MethodPost, serverapi.Route("spaces", member.Space, "inbox", letter.ID, "ack"), "inbox:"+letter.ID, object{}, nil); err != nil {
		t.Fatal(err)
	}
	var answer model.Event
	if err := d.AsRole(ctx, routerToken, http.MethodPost, serverapi.Route("spaces", member.Space, "workers", member.Worker, "messages"), "connie-send", object{"text": "Use the workspace.", "item_id": letter.ID}, &answer); err != nil {
		t.Fatal(err)
	}
	path := serverapi.Route("spaces", member.Space, "workers", member.Worker, "inbox")
	var inbox struct {
		Items []struct {
			Kind string
			Data object
		}
	}
	if err := d.AsRole(ctx, token, http.MethodGet, path, "", nil, &inbox); err != nil {
		t.Fatal(err)
	}
	for _, item := range inbox.Items {
		if item.Kind == "message" && item.Data["item_id"] == letter.ID && item.Data["work_id"] == answer.ID {
			var ack object
			if err := d.AsRole(ctx, token, http.MethodPost, path+"/"+answer.ID+"/ack", "ack", object{}, &ack); err != nil {
				t.Fatal(err)
			}
			if ack["state"] != "read" {
				t.Fatal(ack)
			}
			return
		}
	}
	t.Fatal("answer missing from Worker inbox")
}

func TestIntegrationCooperativeSessionCanReregisterAfterProjectDeletion(t *testing.T) {
	synctest.Test(t, checkCooperativeSessionCanReregisterAfterProjectDeletion)
}

func checkCooperativeSessionCanReregisterAfterProjectDeletion(t *testing.T) {
	f := newProject(t, nil)
	d := f.Daemon
	start := model.Registration{SessionRef: model.SessionRef{Origin: d.HTTP.Origin(), Session: "cs_reuse"},
		CWD: d.Workspace, Name: "Reused Worker", RequestID: "old-project"}
	old, err := d.Team.StartProject(t.Context(), start, "old project")
	if err != nil {
		t.Fatal(err)
	}
	binding := readBinding(t, d, old.Session)
	path := serverapi.Route("spaces", old.Space, "cooperative-membership")
	status := object{"session_id": old.Session, "membership_epoch": old.Epoch, "registration_hash": auth.Digest([]byte(binding.Registration))}
	if current := f.Post("daemon-test", path, "membership-status", status); current["state"] != "attached" {
		t.Fatalf("initial membership: %v", current)
	}
	f.Post("user-test", serverapi.Route("workbench", "spaces", old.Space, "delete"), "delete-old", object{})
	if current := f.Post("daemon-test", path, "membership-status", status); current["state"] != "detached" {
		t.Fatalf("deleted membership: %v", current)
	}
	var fault *serverapi.HTTPError
	if err := f.Daemon.AsRole(t.Context(), "other-daemon-grant", http.MethodPost, path, "foreign-membership", status, nil); !errors.As(err, &fault) || fault.Status != 403 {
		t.Fatalf("different controller grant could look up the deleted membership: %v", err)
	}
	status["membership_epoch"] = old.Epoch + 1
	if err := f.Daemon.AsRole(t.Context(), "daemon-test", http.MethodPost, path, "wrong-epoch", status, nil); !errors.As(err, &fault) || fault.Status != 403 {
		t.Fatalf("incorrect epoch could look up the deleted membership: %v", err)
	}
	start.RequestID = "new-project"
	replacement, err := d.Team.StartProject(t.Context(), start, "new project")
	if err != nil || replacement.Space == old.Space || replacement.State != "attached" {
		t.Fatalf("replacement membership: %+v, %v", replacement, err)
	}
	if readBinding(t, d, old.Session).Registration == binding.Registration {
		t.Fatal("replacement reused the old registration")
	}
}
