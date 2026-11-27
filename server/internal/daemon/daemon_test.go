package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"connie/server"
	"connie/server/internal/host"
	"connie/server/internal/localstore"
)

type transportFunc func(*http.Request) (*http.Response, error)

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

func localTransport(handler http.Handler) *HTTP {
	return &HTTP{origin: "http://connie.invalid", client: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		return rec.Result(), nil
	})}}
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

func TestMockRouterAcrossServerAndDaemonRestart(t *testing.T) {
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
	cfg, err := server.ParseConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	openServer := func() *server.Server {
		api, err := server.Open(cfg, filepath.Join(home, "server.db"), filepath.Join(home, "artifacts"), server.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return api
	}
	app := openServer()
	defer func() { app.Close() }()
	runtime := host.New(t.Context(), "", "", "app-server", true)
	defer runtime.Close()
	d := &Daemon{Store: s, Host: runtime, HTTP: localTransport(app), ID: "daemon-a", Token: daemonToken, Mode: "mock"}
	post := func(token, path, id string, body object) map[string]any {
		t.Helper()
		var result object
		if err := d.asRole(t.Context(), token, http.MethodPost, Route(strings.Split(path, "/")...), id, body, &result); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return result
	}
	post(daemonToken, "daemons/daemon-a/capabilities", "declare", object{"capabilities": object{"http_fallback": true, "tools": []string{"codex"}, "bind_existing": true, "input_busy": true, "exclusive_turn": true}})
	createToken := post(daemonToken, "tokens", "worker-create", object{"role": "worker", "session_id": "session", "create_request": "create", "cwd": home, "scope": scope})["token"].(string)
	space := post(createToken, "spaces", "create", object{"goal": "test goal", "scope": scope})["space_id"].(string)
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

func TestCooperativeDaemonAgainstServer(t *testing.T) {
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
	cfg, err := server.ParseConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	openServer := func() *server.Server {
		api, err := server.Open(cfg, filepath.Join(home, "server.db"), filepath.Join(home, "artifacts"), server.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return api
	}
	app := openServer()
	defer func() { app.Close() }()
	runtime := host.New(t.Context(), "", "", "app-server", true)
	defer runtime.Close()
	d := &Daemon{Store: s, Host: runtime, HTTP: localTransport(app), ID: "daemon-a", Token: daemonToken, Mode: "mock", Workspace: home}
	post := func(token, path, id string, body object) map[string]any {
		t.Helper()
		var result object
		if err := d.asRole(t.Context(), token, http.MethodPost, Route(strings.Split(path, "/")...), id, body, &result); err != nil {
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
		Goal: "test goal", Request: "review-create", Registration: strings.Repeat("a", 64),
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
	claimPath := Route("spaces", space, "workers", member.ID, "claims")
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
	detachPath := Route("spaces", space, "workers", member.ID, "detach")
	if err := d.asRole(t.Context(), oldMember.Token, http.MethodPost, detachPath, "review-detach", object{}, nil); !IsAuthRejection(err) {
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
	detachPath = Route("spaces", space, "workers", member.ID, "detach")
	if err := d.asRole(t.Context(), oldMember.Token, http.MethodPost, detachPath, "idle-detach", object{}, nil); !IsAuthRejection(err) {
		t.Fatalf("old idle member credential rejection = %v", err)
	}
	memberRequest.Refresh = true
	fresh = getCredential(memberRequest)
	if err := d.asRole(t.Context(), fresh.Token, http.MethodPost, detachPath, "idle-detach", object{}, &detached); err != nil || detached["state"] != "detached" {
		t.Fatalf("idle detach with renewed credential: %v, %v", detached, err)
	}
}
