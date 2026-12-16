package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
	"connie/tests/integration/testserver"
)

type transportFunc func(r *http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func setupStore(t *testing.T) *localstore.Store {
	t.Helper()
	path := t.TempDir()
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := localstore.Open(filepath.Join(path, "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func localTransport(handler http.Handler) *collabclient.HTTP {
	return collabclient.NewWithClient("http://connie.invalid", &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		return rec.Result(), nil
	})})
}

func TestScanDurablePrefixAndVerifiedDetail(t *testing.T) {
	store := setupStore(t)
	large := []byte(fmt.Sprintf(`{"space_id":"s","daemon_id":"daemon-a","work_id":"item-b","text":"%s"}`, strings.Repeat("a", 300*1024)))
	chunks := [][]byte{large[:96*1024], large[96*1024 : 192*1024], large[192*1024 : 288*1024], large[288*1024:]}
	broken := true
	api := localTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("cursor")
		switch cursor {
		case "":
			if r.URL.Query().Get("after") != "0" {
				t.Errorf("scan resumed beyond completed checkpoint: %v", r.URL)
			}
			json.NewEncoder(w).Encode(object{"server_epoch": "e", "items": []object{{"space_id": "s", "daemon_id": "daemon-a", "work_id": "item-a"}}, "claims": []object{},
				"has_more": true, "scan_complete": false, "next_page_cursor": "next", "checkpoint_after": 0, "next_cursor": 0})
		case "next":
			if broken {
				w.WriteHeader(503)
				json.NewEncoder(w).Encode(object{"code": "unavailable"})
				return
			}
			json.NewEncoder(w).Encode(object{"server_epoch": "e", "items": []object{{"work_id": "item-b", "detail_cursor": "chunk-0"}}, "claims": []object{},
				"has_more": false, "scan_complete": true, "next_page_cursor": nil, "checkpoint_after": 10, "next_cursor": 10})
		default:
			var n int
			if _, err := fmt.Sscanf(cursor, "chunk-%d", &n); err != nil || n < 0 || n >= len(chunks) {
				t.Errorf("invalid cursor %q", cursor)
				w.WriteHeader(400)
				return
			}
			next := ""
			if n+1 < len(chunks) {
				next = fmt.Sprintf("chunk-%d", n+1)
			}
			json.NewEncoder(w).Encode(object{"server_epoch": "e", "length": len(large), "digest": digest(large), "chunk": base64.StdEncoding.EncodeToString(chunks[n]), "next_page_cursor": next})
		}
	}))
	daemon := &Daemon{Store: store, HTTP: api, ID: "daemon-a"}
	if _, err := daemon.scan(t.Context(), localstore.Scan{}); err == nil {
		t.Fatal("accepted failed second page")
	}
	scan, err := store.Scan()
	if err != nil || scan.Checkpoint != 0 || scan.Page != "next" {
		t.Fatalf("partial scan = %+v, %v", scan, err)
	}
	items, err := store.Rows(localstore.Inbox)
	if err != nil || len(items) != 1 || items[0].ID != "item-a" {
		t.Fatalf("first page wasn't staged: %v, %v", items, err)
	}
	broken = false
	if _, err := daemon.scan(t.Context(), scan); err != nil {
		t.Fatal(err)
	}
	scan, err = store.Scan()
	if err != nil || scan.Checkpoint != 10 || scan.Page != "" {
		t.Fatalf("final scan = %+v, %v", scan, err)
	}
	items, err = store.Rows(localstore.Inbox)
	if err != nil || len(items) != 2 || string(items[1].JSON) != string(large) {
		t.Fatalf("verified detail missing: %d rows, %v", len(items), err)
	}
}

func TestOutboxPermanentConflictAndIndependentRetry(t *testing.T) {
	s := setupStore(t)
	var delivered []string
	d := &Daemon{Store: s, ID: "daemon-a", HTTP: localTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID  string `json:"request_id"`
			Seq int64
		}
		json.NewDecoder(r.Body).Decode(&body)
		delivered = append(delivered, body.ID)
		switch body.ID {
		case "a:1":
			w.WriteHeader(503)
			json.NewEncoder(w).Encode(object{"code": "unavailable"})
		case "b:1":
			w.WriteHeader(409)
			json.NewEncoder(w).Encode(object{"code": "hash_conflict"})
		default:
			json.NewEncoder(w).Encode(object{"last_seq": body.Seq})
		}
	}))}
	for _, id := range []string{"a", "b", "c"} {
		r := row{ID: id, Spec: host.Spec{Claim: id}}
		if err := d.stage(localstore.Queue, r, "started", object{}); err != nil {
			t.Fatal(err)
		}
		if id == "a" {
			r.Seq = 1
			if err := d.stage(localstore.Queue, r, "stopped", object{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := d.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(delivered, ",") != "a:1,b:1,c:1" {
		t.Fatalf("delivery order %v", delivered)
	}
	var quarantined outgoing
	if err := s.Transaction(func(tx *localstore.Tx) error { _, err := tx.Get(localstore.Outbox, "b:1", &quarantined); return err }); err != nil {
		t.Fatal(err)
	}
	if quarantined.State != "quarantined" {
		t.Fatalf("outbox row %+v", quarantined)
	}
}

func TestDaemonServerIntegrationMockRouterAcrossServerAndDaemonRestart(t *testing.T) {
	s := setupStore(t)
	home := t.TempDir()
	userToken, daemonToken := "user-test", "daemon-test"
	scope := object{"directories": []string{home}, "actions": []string{"edit"}}
	config, _ := json.Marshal(object{"mock": false, "fixture_bearer": "disabled", "executors": []any{}, "mock_sources": []any{}, "artifact_media_types": []string{"text/plain"},
		"collab_credentials": []object{
			{"bearer_hash": digest([]byte(userToken)), "bearer_segments": 1, "role": "user", "subject": "owner"},
			{"bearer_hash": digest([]byte(daemonToken)), "bearer_segments": 1, "role": "daemon", "subject": "controller", "owner_id": "owner", "daemon_id": "daemon-a", "scope": scope},
		},
	})
	openServer := func() testserver.Server {
		api, err := testserver.Open(config, home)
		if err != nil {
			t.Fatal(err)
		}
		return api
	}
	app := openServer()
	defer func() { app.Close() }()
	runtime := host.New(t.Context(), "", "", "app-server", true)
	defer runtime.Close()
	recorded := &replyTestHost{Host: runtime}
	d := &Daemon{Store: s, Host: recorded, HTTP: localTransport(app), ID: "daemon-a", Token: daemonToken, Mode: "mock"}
	post := func(token, path, id string, body object) map[string]any {
		t.Helper()
		var result object
		if err := d.asRole(t.Context(), token, http.MethodPost, collabclient.Route(strings.Split(path, "/")...), id, body, &result); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return result
	}
	post(daemonToken, "daemons/daemon-a/capabilities", "declare", object{"capabilities": object{"http_fallback": true, "tools": []string{"codex"}, "bind_existing": true, "input_busy": true, "exclusive_turn": true}})
	createToken := post(daemonToken, "tokens", "worker-create", object{"role": "worker", "session_id": "session", "create_request": "create", "cwd": home, "scope": scope})["token"].(string)
	space := post(createToken, "spaces", "create", object{"name": "test goal", "scope": scope})["space_id"].(string)
	attachToken := post(daemonToken, "tokens", "worker-attach", object{"role": "worker", "space_id": space, "session_id": "session", "cwd": home, "attach_proof_hash": digest([]byte("proof"))})["token"].(string)
	post(attachToken, "spaces/"+space+"/attachments", "attach", object{"session_id": "session", "cwd": home, "tool": "codex", "attach_proof": "proof",
		"capabilities": object{"bind_existing": true, "input_busy": true, "exclusive_turn": true}})
	post(attachToken, "spaces/"+space+"/wake", "wake", object{})
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, found, err := d.get(localstore.Router, space)
	if err != nil || !found || first.State != "running" || first.Claim == "" {
		t.Fatalf("Router did not start: %+v %t %v", first, found, err)
	}
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jX1cAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	if err := writer.WriteField("message", `{"request_id":"image-message","text":"Describe the attached image."}`); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("images", "sample.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(png); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, collabclient.Route("spaces", space, "messages"), &form)
	req.Header.Set("Authorization", "Bearer "+userToken)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	res := httptest.NewRecorder()
	app.ServeHTTP(res, req)
	var message struct {
		ID string `json:"message_id"`
	}
	if res.Code != 202 || json.Unmarshal(res.Body.Bytes(), &message) != nil || message.ID == "" {
		t.Fatalf("image POST: %d %s", res.Code, res.Body)
	}
	firstEpoch := d.epoch
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	app = openServer()
	d.HTTP = localTransport(app)
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	next, _, err := d.get(localstore.Router, space)
	if err != nil || next.State != "running" || next.Claim != first.Claim || next.Session != first.Session || next.Seq != first.Seq+1 || firstEpoch == d.epoch {
		t.Fatalf("same-host recovery failed: first=%+v next=%+v err=%v", first, next, err)
	}
	if recorded.spec.ReplyMessageID != message.ID || !strings.HasPrefix(recorded.text, expectedCollaborationHeader(space)) ||
		!strings.Contains(recorded.text, "Describe the attached image.") || !strings.Contains(recorded.text, executeInboxAssignment) ||
		!strings.Contains(recorded.text, "--ack "+message.ID) || len(recorded.images) != 1 ||
		recorded.images[0].MediaType != "image/png" || !bytes.Equal(recorded.images[0].Bytes, png) {
		t.Fatalf("Router input did not contain the reminder and original image: %+v, %q", recorded.spec, recorded.text)
	}
	recovered := host.New(t.Context(), "", "", "app-server", true)
	defer recovered.Close()
	restarted := &Daemon{Store: s, Host: recovered, HTTP: d.HTTP, ID: d.ID, Token: d.Token, Mode: "mock"}
	if err := restarted.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	last, _, err := restarted.get(localstore.Router, space)
	if err != nil || last.State != "unknown" || last.Claim != first.Claim {
		t.Fatalf("daemon restart without evidence: %+v, %v", last, err)
	}
	if _, err := recovered.Inspect(context.Background(), last.Claim); !errors.Is(err, host.ErrUnavailable) {
		t.Fatalf("unknown claim was started: %v", err)
	}
}

func TestDaemonServerIntegrationCooperativeDaemonAgainstServer(t *testing.T) {
	s := setupStore(t)
	home := t.TempDir()
	userToken, daemonToken := "user-test", "daemon-test"
	scope := object{"directories": []string{home}, "actions": []string{"edit"}}
	config, _ := json.Marshal(object{"mock": false, "fixture_bearer": "disabled", "executors": []any{}, "mock_sources": []any{}, "artifact_media_types": []string{"text/plain"},
		"collab_credentials": []object{
			{"bearer_hash": digest([]byte(userToken)), "bearer_segments": 1, "role": "user", "subject": "owner"},
			{"bearer_hash": digest([]byte(daemonToken)), "bearer_segments": 1, "role": "daemon", "subject": "controller", "owner_id": "owner", "daemon_id": "daemon-a", "scope": scope},
		},
	})
	openServer := func() testserver.Server {
		api, err := testserver.Open(config, home)
		if err != nil {
			t.Fatal(err)
		}
		return api
	}
	app := openServer()
	defer func() { app.Close() }()
	runtime := host.New(t.Context(), "", "", "app-server", true)
	defer runtime.Close()
	d := &Daemon{Store: s, Host: &replyTestHost{Host: runtime}, HTTP: localTransport(app), ID: "daemon-a", Token: daemonToken, Mode: "mock", Workspace: home}
	post := func(token, path, id string, body object) map[string]any {
		t.Helper()
		var result object
		if err := d.asRole(t.Context(), token, http.MethodPost, collabclient.Route(strings.Split(path, "/")...), id, body, &result); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return result
	}
	post(daemonToken, "daemons/daemon-a/capabilities", "declare", object{"capabilities": object{"http_fallback": true, "tools": []string{"codex"}, "bind_existing": true, "input_busy": true, "exclusive_turn": true}})
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	registered, err := d.coop(t.Context(), sessionCommand{
		Op: "start_cooperative", Session: "cs_review", CWD: home, Name: "Review",
		ProjectName: "test goal", Request: "review-create", Registration: strings.Repeat("a", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	member := registered.(membership)
	space := member.Space
	if err := d.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, found, err := d.get(localstore.Router, space)
	if err != nil || !found || first.State != "running" || first.Claim == "" {
		t.Fatalf("Router did not start: %+v %t %v", first, found, err)
	}
	router, err := d.role(t.Context(), object{"role": "router", "space_id": space, "claim_id": first.Claim})
	if err != nil {
		t.Fatal(err)
	}
	base := "spaces/" + space
	post(router, base+"/decisions", "review-decision", object{"question": "Ready to review?"})
	task := post(router, base+"/tasks", "review-task", object{"worker_id": member.ID, "instruction": "Review", "scope": scope})["task_id"].(string)
	memberRequest := sessionCommand{Op: "member_credential", Space: space, Session: member.Session,
		Epoch: strconv.FormatInt(member.Epoch, 10), Registration: strings.Repeat("a", 64)}
	testRouterWriteback(t, d, app, userToken, router, first)
	testCooperativeQuestion(t, d, memberRequest, member, router)

	missing := memberRequest
	missing.Op, missing.Task, missing.Request = "claim_cooperative", "missing-task", "missing-request"
	rejected, status := d.cooperativeControl(t.Context(), missing)
	fault := rejected.(map[string]any)
	if status != http.StatusNotFound || fault["code"] != "not_found" || fault["claim_outcome"] != "not_sent" {
		t.Fatalf("missing task IPC reply: HTTP %d %v", status, rejected)
	}

	getCredential := func(request sessionCommand) credential {
		t.Helper()
		value, err := d.coop(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		return value.(credential)
	}
	restartServer := func() {
		t.Helper()
		app.Close()
		app = openServer()
		d.HTTP = localTransport(app)
		// Leave the daemon's polling epoch and credential cache untouched.
	}
	original := getCredential(memberRequest)
	claimPath := collabclient.Route("spaces", space, "workers", member.ID, "claims")
	d.HTTP = localTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == claimPath && r.Header.Get("Authorization") == "Bearer "+original.Token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		app.ServeHTTP(w, r)
	}))
	claimed, err := d.coop(t.Context(), sessionCommand{
		Op: "claim_cooperative", Space: space, Session: member.Session, Task: task,
		Request: "review-claim", Epoch: memberRequest.Epoch, Registration: strings.Repeat("a", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	claim := claimed.(work)
	// The Server already committed the claim, but a proxy can replace the
	// replay response with a generic denial.
	d.HTTP = localTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == claimPath {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("proxy access denied"))
			return
		}
		app.ServeHTTP(w, r)
	}))
	replay := memberRequest
	replay.Op, replay.Task, replay.Request = "claim_cooperative", task, "review-claim"
	reply, status := d.cooperativeControl(t.Context(), replay)
	if status != http.StatusForbidden || reply.(object)["claim_outcome"] != "unknown" {
		t.Fatalf("proxy denial for committed claim: HTTP %d %v", status, reply)
	}
	d.HTTP = localTransport(app)
	if reply, err := d.coop(t.Context(), replay); err != nil || reply.(work).Claim != claim.Claim {
		t.Fatalf("recover original claim: %v, %v", reply, err)
	}

	taskRequest := memberRequest
	taskRequest.Op, taskRequest.Task, taskRequest.Request = "task_credential", task, claim.Claim
	oldTask := getCredential(taskRequest)
	oldMember := getCredential(memberRequest)
	if oldMember.Token == original.Token || oldMember.Epoch != oldTask.Epoch {
		t.Fatal("claim did not renew the member credential")
	}
	restartServer()
	detachPath := collabclient.Route("spaces", space, "workers", member.ID, "detach")
	if err := d.asRole(t.Context(), oldMember.Token, http.MethodPost, detachPath, "review-detach", object{}, nil); !collabclient.IsAuthRejection(err) {
		t.Fatalf("old member credential rejection = %v", err)
	}
	bad := memberRequest
	bad.Epoch, bad.Refresh = strconv.FormatInt(member.Epoch+1, 10), true
	if _, err := d.coop(t.Context(), bad); !errors.Is(err, host.ErrBinding) {
		t.Fatalf("wrong membership epoch rejection = %v", err)
	}
	memberRequest.Refresh = true
	fresh := getCredential(memberRequest)
	if fresh.Token == oldMember.Token || fresh.Epoch == oldMember.Epoch || fresh.Epoch == d.epoch {
		t.Fatal("refresh did not issue a new credential ahead of the next poll")
	}
	var detached object
	if err := d.asRole(t.Context(), fresh.Token, http.MethodPost, detachPath, "review-detach", object{}, &detached); err != nil || detached["state"] != "detaching" {
		t.Fatalf("detach with renewed credential: %v, %v", detached, err)
	}

	taskRequest.Refresh = true
	freshTask := getCredential(taskRequest)
	if freshTask.Token == oldTask.Token || freshTask.Epoch != fresh.Epoch {
		t.Fatal("task refresh did not issue a credential for the current server epoch")
	}
	ack := post(freshTask.Token, base+"/tasks/"+task+"/reports", "review-result", object{
		"kind": "result", "seq": 1, "evidence": object{
			"source": "self_report", "task_id": task, "claim_id": claim.Claim, "session_id": member.Session,
			"membership_epoch": member.Epoch, "state": "succeeded", "work_finished": true,
		},
	})
	if ack["last_seq"] != float64(1) {
		t.Fatal(ack)
	}
	// A second member without an active claim detaches immediately after a restart.
	registered, err = d.coop(t.Context(), sessionCommand{
		Op: "attach_cooperative", Space: space, Session: "cs_detach", CWD: home, Name: "Detach",
		Request: "attach-detach", Registration: strings.Repeat("b", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	member = registered.(membership)
	memberRequest.Session, memberRequest.Registration = member.Session, strings.Repeat("b", 64)
	memberRequest.Refresh = false
	oldMember = getCredential(memberRequest)
	restartServer()
	detachPath = collabclient.Route("spaces", space, "workers", member.ID, "detach")
	if err := d.asRole(t.Context(), oldMember.Token, http.MethodPost, detachPath, "idle-detach", object{}, nil); !collabclient.IsAuthRejection(err) {
		t.Fatalf("old idle member credential rejection = %v", err)
	}
	memberRequest.Refresh = true
	fresh = getCredential(memberRequest)
	if err := d.asRole(t.Context(), fresh.Token, http.MethodPost, detachPath, "idle-detach", object{}, &detached); err != nil || detached["state"] != "detached" {
		t.Fatalf("idle detach with renewed credential: %v, %v", detached, err)
	}
}

type replyTestHost struct {
	host.Host
	spec   host.Spec
	text   string
	images []host.Image
}

func (h *replyTestHost) Input(ctx context.Context, spec host.Spec, text string, images ...host.Image) (host.Evidence, error) {
	h.spec, h.text, h.images = spec, text, images
	return h.Host.Input(ctx, spec, text, images...)
}

func TestFeishuDeliveryRequiresRouterWriteback(t *testing.T) {
	runtime := host.New(t.Context(), "", "", "", true)
	defer runtime.Close()
	d := &Daemon{Host: runtime, Store: setupStore(t)}
	w := work{ID: "feishu-message", Space: "space", Kind: "message", TargetRole: "router",
		Text: "飞书问题", Origin: json.RawMessage(`{"channel":"feishu"}`)}
	if err := d.deliver(t.Context(), w, localstore.Record{}); err != nil {
		t.Fatal(err)
	}
	var saved work
	var found bool
	if err := d.Store.Transaction(func(tx *localstore.Tx) error {
		var err error
		found, err = tx.Get(localstore.Inbox, w.ID, &saved)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !found || saved.Delivery != "unsupported" {
		t.Fatalf("delivery state = %q, found = %v", saved.Delivery, found)
	}
}

func testRouterWriteback(t *testing.T, d *Daemon, app http.Handler, userToken, routerToken string, router row) {
	t.Helper()
	ctx := t.Context()
	original := d.HTTP
	defer func() { d.HTTP = original }()
	testHost := d.Host.(*replyTestHost)
	facts := hostFacts{store: d.Store}
	router.Spec.Space = router.Space
	if _, err := d.hostTool(ctx, host.Evidence{Spec: router.Spec}, routerToken, "call", "reply", nil); !errors.Is(err, host.ErrUnavailable) {
		t.Fatalf("removed tool returned %v", err)
	}
	for _, mode := range []string{"retry", "cli-first", "race", "oversize-retry", "oversize-conflict"} {
		var message struct {
			ID string `json:"message_id"`
		}
		if err := d.asRole(ctx, userToken, http.MethodPost, collabclient.Route("spaces", router.Space, "messages"), "message-"+mode, object{"text": "ask " + mode}, &message); err != nil {
			t.Fatal(err)
		}
		if err := d.Cycle(ctx); err != nil {
			t.Fatal(err)
		}
		if testHost.spec.ReplyMessageID != message.ID || !strings.Contains(testHost.text, "--item "+message.ID+" --json") ||
			!strings.Contains(testHost.text, "ask "+mode) ||
			!strings.HasPrefix(testHost.text, expectedCollaborationHeader(router.Space)) ||
			!strings.Contains(testHost.text, executeInboxAssignment) ||
			!strings.Contains(testHost.text, "Connie will put it in the original conversation") {
			t.Fatalf("incorrect PMO reminder: %+v, %q", testHost.spec, testHost.text)
		}
		var entry object
		inboxPath := collabclient.Route("spaces", router.Space, "inbox", message.ID)
		if err := d.asRole(ctx, routerToken, http.MethodGet, inboxPath, "", nil, &entry); err != nil {
			t.Fatal(err)
		}
		if data, ok := entry["data"].(map[string]any); !ok || data["text"] != "ask "+mode {
			t.Fatalf("missing PMO message from Router inbox: %v", entry)
		}
		reply := host.RouterReply{Space: router.Space, Claim: router.Claim, Session: router.Session, Thread: "thread", Turn: "turn", MessageID: message.ID, Text: "automatic answer"}
		if err := facts.SaveRouterReply(reply); err != nil {
			t.Fatal(err)
		}
		reply.Text = "must not overwrite"
		if err := facts.SaveRouterReply(reply); err != nil {
			t.Fatal(err)
		}
		path := collabclient.Route("spaces", router.Space, "messages", message.ID, "replies")
		sendCLIReply := func() {
			t.Helper()
			if err := d.asRole(ctx, routerToken, http.MethodPost, path, "cli-"+mode, object{"text": "explicit answer"}, nil); err != nil {
				t.Error(err)
			}
		}
		if mode == "cli-first" || mode == "oversize-conflict" {
			sendCLIReply()
		}
		var requestIDs []string
		d.HTTP = localTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(mode, "oversize-") && r.Method == http.MethodGet &&
				r.URL.Path == collabclient.Route("spaces", router.Space, "log") {
				_, _ = io.WriteString(w, `{"items":[],"padding":"`+strings.Repeat("x", detailLimit)+`"}`)
				return
			}
			if r.Method == http.MethodPost && r.URL.Path == path {
				var body object
				raw, err := io.ReadAll(r.Body)
				if err != nil || json.Unmarshal(raw, &body) != nil {
					t.Error("cannot decode reply request")
					w.WriteHeader(400)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(raw))
				requestIDs = append(requestIDs, body["request_id"].(string))
				if body["text"] != "automatic answer" {
					t.Error("pending reply was overwritten")
				}
				if (mode == "retry" || mode == "oversize-retry") && len(requestIDs) == 1 {
					w.Header().Set("Retry-After", "2")
					w.WriteHeader(503)
					return
				}
				if mode == "race" {
					if err := (&Daemon{HTTP: original}).asRole(ctx, routerToken, http.MethodPost, path, "racing-cli", object{"text": "explicit answer"}, nil); err != nil {
						t.Error(err)
					}
				}
			}
			app.ServeHTTP(w, r)
		}))
		if err := d.Cycle(ctx); err != nil {
			t.Fatal(err)
		}
		key := routerReplyPrefix + message.ID
		var stored pendingRouterReply
		checkState := func(state string) {
			t.Helper()
			err := d.Store.Transaction(func(tx *localstore.Tx) error {
				found, err := tx.Get(localstore.Host, key, &stored)
				if err == nil && !found {
					return errors.New("pending record missing")
				}
				return err
			})
			if err != nil || stored.State != state {
				t.Fatalf("%s: record state=%q, err=%v", mode, stored.State, err)
			}
		}
		text, state, posts := "explicit answer", "skipped", 0
		switch mode {
		case "retry", "oversize-retry":
			checkState("pending")
			if stored.Attempts != 1 || stored.Next <= time.Now().Add(time.Second).UnixMilli() {
				t.Fatalf("retry not scheduled: %+v", stored)
			}
			stored.Next = 0
			if err := d.Store.Transaction(func(tx *localstore.Tx) error { return tx.Save(localstore.Host, key, stored) }); err != nil {
				t.Fatal(err)
			}
			if err := d.Cycle(ctx); err != nil {
				t.Fatal(err)
			}
			text, state, posts = "automatic answer", "sent", 2
		case "race", "oversize-conflict":
			posts = 1
		}
		checkState(state)
		if len(requestIDs) != posts {
			t.Fatalf("%s: got %d POSTs, want %d", mode, len(requestIDs), posts)
		}
		for _, id := range requestIDs {
			if id != digest([]byte("router-auto-reply:"+router.Space+":"+message.ID)) {
				t.Fatalf("%s: unstable request ID", mode)
			}
		}
		d.HTTP = original
		var log struct {
			Items []struct {
				Kind string
				Data object
			}
		}
		if err := d.asRole(ctx, routerToken, http.MethodGet, collabclient.Route("spaces", router.Space, "log"), "", nil, &log); err != nil {
			t.Fatal(err)
		}
		var count int
		for _, event := range log.Items {
			if event.Kind == "reply" && event.Data["item_id"] == message.ID {
				count++
				if event.Data["text"] != text {
					t.Fatal(event.Data)
				}
			}
		}
		if count != 1 {
			t.Fatalf("%s: %d replies", mode, count)
		}
	}
}

func TestRouterReplySaveFailureDiagnostic(t *testing.T) {
	store := setupStore(t)
	facts := hostFacts{store: store}
	messageID := "message-sensitive-id"
	if err := facts.DiagnoseRouterReplyFailure(messageID); err != nil {
		t.Fatal(err)
	}
	var got object
	err := store.Transaction(func(tx *localstore.Tx) error {
		found, err := tx.Get(localstore.Diagnostics, routerReplyPrefix+"save:"+digest([]byte(messageID)), &got)
		if err == nil && !found {
			return errors.New("diagnostic missing")
		}
		return err
	})
	if err != nil || len(got) != 1 || got["state"] != "quarantined" {
		t.Fatalf("unexpected diagnostic: %v, %v", got, err)
	}
}

func testCooperativeQuestion(t *testing.T, d *Daemon, request sessionCommand, member membership, routerToken string) {
	t.Helper()
	ctx := t.Context()
	value, err := d.coop(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	token := value.(credential).Token
	var letter work
	if err := d.asRole(ctx, token, http.MethodPost, collabclient.Route("spaces", member.Space, "router", "messages"), "worker-letter", object{"text": "New letter"}, &letter); err != nil {
		t.Fatal(err)
	}
	if err := d.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	capture := d.Host.(*replyTestHost)
	if capture.spec.Work != letter.ID || capture.spec.ReplyMessageID != "" ||
		!strings.Contains(capture.text, "--target "+member.ID+" --reply-to "+letter.ID) ||
		strings.Contains(capture.text, "original conversation") {
		t.Fatalf("incorrect Worker conversation reminder: %+v %q", capture.spec, capture.text)
	}
	var question work
	if err := d.asRole(ctx, token, http.MethodPost, collabclient.Route("spaces", member.Space, "questions"), "ask-router", object{"text": "What directory?"}, &question); err != nil {
		t.Fatal(err)
	}
	if err := d.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	h := d.Host.(*replyTestHost)
	if h.spec.ReplyMessageID != "" || !strings.Contains(h.text, "connie inbox --space "+member.Space+" --item "+question.ID) ||
		!strings.Contains(h.text, "connie send --space "+member.Space+" --target "+member.ID+" --reply-to "+question.ID) ||
		!strings.Contains(h.text, "What directory?") ||
		!strings.HasPrefix(h.text, expectedCollaborationHeader(member.Space)) ||
		!strings.Contains(h.text, "--ack "+question.ID) || strings.Contains(h.text, "connie reply ") ||
		strings.Contains(h.text, executeInboxAssignment) {
		t.Fatalf("incorrect question reminder: %q", h.text)
	}
	var answer work
	if err := d.asRole(ctx, routerToken, http.MethodPost, collabclient.Route("spaces", member.Space, "messages", question.ID, "replies"), "connie-reply", object{"text": "Use the workspace."}, &answer); err != nil {
		t.Fatal(err)
	}
	path := collabclient.Route("spaces", member.Space, "workers", member.ID, "inbox")
	var inbox struct {
		Items []struct {
			Kind string
			Data object
		}
	}
	if err := d.asRole(ctx, token, http.MethodGet, path, "", nil, &inbox); err != nil {
		t.Fatal(err)
	}
	for _, item := range inbox.Items {
		if item.Kind == "reply" && item.Data["item_id"] == question.ID && item.Data["work_id"] == answer.ID {
			var ack object
			if err := d.asRole(ctx, token, http.MethodPost, path+"/"+answer.ID+"/ack", "ack", object{}, &ack); err != nil {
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
