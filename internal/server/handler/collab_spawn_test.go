package handler

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/service"
)

func TestCollabL1Spawn(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	message := l.write(l.space+"/messages", "user-a", "scope-spawn", Object{"text": "Review the project"}, 202)
	l.write(l.space+"/spawns", l.router, "foreign-source", Object{
		"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "review", "source_item_id": "missing-item",
	}, 403)
	create := func(req string) (string, Object) {
		b := Object{"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "review", "source_item_id": message["message_id"]}
		sp := l.write(l.space+"/spawns", l.router, req, b, 202)
		key := wirejson.Str(sp, "spawn_id")
		return key, l.call("GET", l.space+"/spawns/"+key, l.router, nil, 200)
	}
	key, sp := create("spawn")
	if again, _ := create("spawn"); again != key {
		t.Fatalf("spawn replay created %s instead of %s", again, key)
	}
	log := wirejson.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items")
	requests := 0
	for _, entry := range log {
		item := entry.(Object)
		if item["kind"] == "spawn_requested" {
			requests++
			if data := wirejson.Obj(item, "data"); data["spawn_id"] != key || !wirejson.Has(data, "created_at") || wirejson.Has(data, "approval_ticket") {
				t.Fatal(data)
			}
		}
	}
	if requests != 1 {
		t.Fatalf("want one pending approval in the conversation, got %d", requests)
	}
	if items := wirejson.List(l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200), "items"); len(items) != 0 {
		t.Fatalf("unapproved spawn was offered to the daemon: %v", items)
	}
	l.reopen()
	l.worker = l.resignWorker("resign-worker-" + l.app.serverEpoch)
	if got := l.call("GET", l.space+"/spawns/"+key, l.worker, nil, 200); wirejson.Str(got, "state") != "pending" || wirejson.Has(got, "approval_ticket") {
		t.Fatal(got)
	}
	if items := wirejson.List(l.call("GET", "/approvals", "user-a", nil, 200), "items"); len(items) != 1 {
		t.Fatal(items)
	}
	l.write("/approvals/"+key, "user-a", "bad-binding", Object{"decision": "approve", "binding_hash": "bad"}, 403)
	l.write("/approvals/"+key, "user-b", "bad-user", Object{"decision": "approve", "binding_hash": sp["binding_hash"]}, 403)
	b := Object{"decision": "approve", "binding_hash": sp["binding_hash"]}
	approved := l.write("/approvals/"+key, "user-a", "approve", b, 200)
	l.write("/approvals/"+key, "user-a", "approve-again", b, 200)
	if wirejson.Str(approved, "state") != "approved" || wirejson.Has(approved, "approval_ticket") {
		t.Fatal(approved)
	}
	l.write("/approvals/"+key, "user-a", "reverse", Object{"decision": "reject", "binding_hash": sp["binding_hash"]}, 409)
	work := l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200)
	if len(wirejson.List(work, "items")) != 1 {
		t.Fatal(work)
	}
	item := wirejson.List(work, "items")[0].(Object)
	claim := l.write("/claims", "daemon-a", "spawn-claim", Object{"daemon_id": "daemon-a", "work_id": item["work_id"]}, 200)
	consume := Object{"daemon_instance_id": "instance-a", "claim_id": claim["claim_id"], "approval_ticket": item["approval_ticket"], "binding_hash": sp["binding_hash"]}
	l.write("/spawns/"+key+"/consume", "daemon-b", "wrong-daemon", consume, 403)
	l.write("/spawns/"+key+"/consume", "daemon-a", "bad-ticket", Object{"daemon_instance_id": "instance-a", "claim_id": claim["claim_id"], "binding_hash": sp["binding_hash"], "approval_ticket": "bad"}, 403)
	launch := l.write("/spawns/"+key+"/consume", "daemon-a", "consume", consume, 200)
	l.write(l.space+"/delete", "user-a", "delete-claimed-spawn", Object{}, 409)
	replay := l.write("/spawns/"+key+"/consume", "daemon-a", "consume-again", consume, 200)
	if wirejson.Str(launch, "launch_id") == "" || replay["launch_id"] != launch["launch_id"] || replay["grant_outcome"] != "already_consumed" {
		t.Fatal(launch)
	}
	l.reopen()
	l.worker = l.resignWorker("resign-worker-" + l.app.serverEpoch)
	if got := l.call("GET", l.space+"/spawns/"+key, l.worker, nil, 200); wirejson.Str(got, "launch_state") != "unknown" {
		t.Fatal(got)
	}
	l.write("/claims/"+l.wakeClaim+"/events", "daemon-a", "resume-router", Object{"seq": 2, "kind": "reconcile", "evidence": Object{
		"session_id": "router-session", "verified": true,
	}}, 200)
	launchPath := "/claims/" + wirejson.Str(claim, "claim_id") + "/events"
	workerStarts := func() []any {
		items := wirejson.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items")
		return slices.DeleteFunc(items, func(item any) bool {
			entry := item.(Object)
			return !wirejson.Enum("started", "bound")(entry["kind"]) || wirejson.Str(wirejson.Obj(entry, "data"), "spawn_id") != key
		})
	}
	if starts := workerStarts(); len(starts) != 0 {
		t.Fatal("worker start announced before host evidence", starts)
	}
	l.write(launchPath, "daemon-a", "spawn-started", Object{"seq": 1, "kind": "started", "evidence": Object{
		"launch_id": launch["launch_id"], "session_id": "spawn-session",
	}}, 200)
	l.write(l.space+"/delete", "user-a", "delete-unbound-spawn", Object{}, 409)
	starts := workerStarts()
	if len(starts) != 1 || wirejson.Str(starts[0].(Object), "kind") != "started" ||
		wirejson.Str(wirejson.Obj(starts[0].(Object), "data"), "session_name") != "reviewer" ||
		wirejson.Has(wirejson.Obj(starts[0].(Object), "data"), "evidence") {
		t.Fatal("expected one public worker launch with the session name", starts)
	}
	spawnWorker := wirejson.Str(l.write("/tokens", "daemon-a", "spawn-worker-token", Object{
		"role": "worker", "space_id": sp["space_id"], "session_id": "spawn-session", "cwd": sp["cwd"], "attach_proof_hash": service.Digest([]byte("spawn-proof")),
	}, 200), "token")
	worker := l.write(l.space+"/attachments", spawnWorker, "attach-spawn", Object{
		"tool": "codex", "session_id": "spawn-session", "cwd": sp["cwd"], "attach_proof": "spawn-proof",
		"capabilities": Object{"bind_existing": true, "input_busy": true, "exclusive_turn": true},
	}, 201)
	bound := Object{"seq": 2, "kind": "bound", "evidence": Object{
		"launch_id": launch["launch_id"], "session_id": "spawn-session", "worker_id": worker["worker_id"],
	}}
	for _, req := range []string{"spawn-bound", "spawn-bound-replay"} {
		l.write(launchPath, "daemon-a", req, bound, 200)
	}
	if starts := workerStarts(); len(starts) != 1 {
		t.Fatal("worker binding duplicated the start event", starts)
	}
	visible := l.call("GET", l.space+"/spawns/"+key, l.worker, nil, 200)
	if visible["worker_id"] != worker["worker_id"] || wirejson.Str(visible, "launch_state") != "started" {
		t.Fatal(visible)
	}
	people := wirejson.List(l.call("GET", "/workbench"+l.space+"/workers", "user-a", nil, 200), "workers")
	spawned := slices.IndexFunc(people, func(person any) bool {
		return person.(Object)["worker_id"] == worker["worker_id"]
	})
	if spawned < 0 || people[spawned].(Object)["session_name"] != "reviewer" {
		t.Fatal("missing bound member with reviewer role")
	}
	l.router = l.rewake("spawn-rewake")
	entries := wirejson.List(l.call("GET", l.space+"/inbox", l.router, nil, 200), "items")
	ready := 0
	for _, entry := range entries {
		item := entry.(Object)
		if item["kind"] != "worker_ready" {
			continue
		}
		ready++
		data := wirejson.Obj(item, "data")
		if data["spawn_id"] != key || data["worker_id"] != worker["worker_id"] ||
			data["source_item_id"] != message["message_id"] || data["reason"] != "review" {
			t.Fatal(data)
		}
	}
	if ready != 1 {
		t.Fatalf("want one Worker ready notice after bound replay, got %d", ready)
	}
	for _, entry := range wirejson.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items") {
		if entry.(Object)["kind"] == "worker_ready" {
			t.Fatal("internal notice appeared in the workbench", entry)
		}
	}
	key2, sp2 := create("reject")
	l.write("/approvals/"+key2, "user-a", "reject", Object{"decision": "reject", "binding_hash": sp2["binding_hash"]}, 200)
	l.write("/spawns/"+key2+"/consume", "daemon-a", "rejected-consume", consume, 403)
	key3, sp3 := create("expire")
	*l.now = l.now.Add(30 * time.Minute)
	l.write("/approvals/"+key3, "user-a", "expire", Object{"decision": "approve", "binding_hash": sp3["binding_hash"]}, 410)
	l.write("/workbench/approvals/"+key3, "user-a", "workbench-expire", Object{"decision": "approve", "binding_hash": sp3["binding_hash"]}, 410)
	l.write("/spawns/"+key+"/consume", "daemon-a", "consume", consume, 403)
	l.call("GET", l.space, l.worker, nil, 403)
	l.write(l.space+"/delete", "user-a", "delete-after-spawn-bound", Object{}, 200)
}

func TestCollabL1SpaceSpawnAutoApproval(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	other := *l
	other.setupSpace("-other")
	request := func(project *collabL1, tag, state string) Object {
		t.Helper()
		response := project.write(project.space+"/spawns", project.router, tag, Object{
			"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": tag,
		}, 202)
		if response["state"] != state {
			t.Fatal(response)
		}
		return response
	}
	preference := func(project *collabL1, prefix string) any {
		t.Helper()
		return wirejson.Obj(project.call("GET", prefix+project.space, "user-a", nil, 200), "space")["auto_approve_spawn"]
	}
	pending := request(l, "remember", "pending")
	old := request(l, "already-pending", "pending")
	key := wirejson.Str(pending, "spawn_id")
	view := l.call("GET", l.space+"/spawns/"+key, "user-a", nil, 200)
	decision := Object{"decision": "approve", "binding_hash": view["binding_hash"], "auto_approve_spawn": true}
	l.write("/approvals/"+key, "user-b", "wrong-owner", decision, 403)
	l.write("/workbench/approvals/"+key, "user-a", "reject-and-remember", Object{
		"decision": "reject", "binding_hash": view["binding_hash"], "auto_approve_spawn": true,
	}, 400)
	if preference(l, "") == true {
		t.Fatal("failed decisions changed the preference")
	}
	l.write("/workbench/approvals/"+key, "user-a", "enable-auto", decision, 200)
	if preference(l, "/workbench") != true || preference(&other, "") == true {
		t.Fatal("preference did not persist independently by space")
	}
	var stored bool
	if err := l.app.db.QueryRow("SELECT json_extract(data, '$.auto_approve_spawn') FROM collab_space WHERE id=?",
		strings.TrimPrefix(l.space, "/spaces/")).Scan(&stored); err != nil || !stored {
		t.Fatalf("stored preference = %v, error = %v", stored, err)
	}
	otherPending := request(&other, "other-spawn", "pending")
	auto := request(l, "auto-spawn", "approved")
	autoKey := wirejson.Str(auto, "spawn_id")
	if !wirejson.Same(auto, request(l, "auto-spawn", "approved")) {
		t.Fatal("spawn replay changed the response")
	}
	markers := map[string]int{}
	for _, raw := range wirejson.List(l.call("GET", "/workbench"+l.space+"/log", "user-a", nil, 200), "items") {
		e := raw.(Object)
		data := wirejson.Obj(e, "data")
		if data["spawn_id"] == autoKey && data["auto_approved"] == true {
			markers[wirejson.Str(e, "kind")]++
		}
	}
	if markers["spawn_requested"] != 1 || markers["spawn"] != 1 {
		t.Fatal(markers)
	}
	for _, prefix := range []string{"", "/workbench"} {
		items := wirejson.List(l.call("GET", prefix+"/approvals", "user-a", nil, 200), "items")
		if len(items) != 2 || !slices.ContainsFunc(items, func(item any) bool {
			return item.(Object)["spawn_id"] == old["spawn_id"]
		}) {
			t.Fatal(items)
		}
	}
	disable := l.space + "/spawn-auto-approval/disable"
	l.write(disable, l.router, "router-disable", Object{}, 403)
	l.write("/workbench"+disable, "user-b", "other-disable", Object{}, 403)
	l.write("/workbench"+disable, "user-a", "disable-auto", Object{}, 200)
	l.write(disable, "user-a", "disable-auto", Object{}, 200)
	l.write("/approvals/"+key, "user-a", "enable-auto", decision, 200)
	l.write("/approvals/"+key, "user-a", "new-decision-on-approved", decision, 409)
	if preference(l, "") != false {
		t.Fatal("replaying approval after disable re-enabled the preference")
	}
	request(l, "manual-again", "pending")
	request(l, "auto-spawn", "approved")
	enable := other.space + "/spawn-auto-approval/enable"
	other.write(enable, "user-b", "other-enable", Object{}, 403)
	other.write(enable, "user-a", "invalid-enable", Object{"auto_approve_spawn": true}, 400)
	if preference(&other, "") == true {
		t.Fatal("failed writes changed the preference")
	}
	enabled := other.write("/workbench"+enable, "user-a", "settings-enable", Object{}, 200)
	if enabled["auto_approve_spawn"] != true || enabled["space_id"] != strings.TrimPrefix(other.space, "/spaces/") {
		t.Fatal(enabled)
	}
	if again := other.write(enable, "user-a", "enable-again", Object{}, 200); !wirejson.Same(again, enabled) {
		t.Fatal(again)
	}
	otherKey := wirejson.Str(otherPending, "spawn_id")
	if pending := other.call("GET", other.space+"/spawns/"+otherKey, "user-a", nil, 200); pending["state"] != "pending" {
		t.Fatal(pending)
	}
	request(&other, "settings-auto-spawn", "approved")
	other.write(other.space+"/spawn-auto-approval/disable", "user-a", "settings-disable", Object{}, 200)
	if replay := other.write(enable, "user-a", "settings-enable", Object{}, 200); !wirejson.Same(replay, enabled) {
		t.Fatal(replay)
	}
	if preference(&other, "") != false {
		t.Fatal("replaying enable changed the preference after disable")
	}
	request(&other, "settings-manual-spawn", "pending")
	page := l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200)
	for _, raw := range wirejson.List(page, "items") {
		item := raw.(Object)
		if item["spawn_id"] != autoKey {
			continue
		}
		grant := l.write("/spawns/"+autoKey+"/consume", "daemon-a", "auto-consume", l.spawnConsume(item), 200)
		if grant["grant_outcome"] != "granted" || grant["launch_state"] != "claimed" {
			t.Fatal(grant)
		}
		l.reopen()
		if preference(l, "/workbench") != false {
			t.Fatal("disabled preference was lost after restart")
		}
		return
	}
	t.Fatal("automatic approval did not produce consumable daemon work", page)
}

func (l *collabL1) approvedSpawn() (string, Object, Object) {
	l.t.Helper()
	sp := l.write(l.space+"/spawns", l.router, "create-approved", Object{
		"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "private-spawn-message",
	}, 202)
	key := wirejson.Str(sp, "spawn_id")
	path := l.space + "/spawns/" + key
	view := l.call("GET", path, l.router, nil, 200)
	l.write("/approvals/"+key, "user-a", "approve", Object{"decision": "approve", "binding_hash": view["binding_hash"]}, 200)
	return key, view, wirejson.List(l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200), "items")[0].(Object)
}

func (l *collabL1) spawnConsume(item Object) Object {
	l.t.Helper()
	claim := l.write("/claims", "daemon-a", "new-spawn-claim", Object{"work_id": item["work_id"], "daemon_id": "daemon-a"}, 200)
	return Object{"daemon_instance_id": "instance-a", "claim_id": claim["claim_id"], "binding_hash": item["binding_hash"], "approval_ticket": item["approval_ticket"]}
}

func TestCollabL1SpawnGrantAcrossDaemonInstances(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	key, _, first := l.approvedSpawn()
	second := wirejson.List(l.call("GET", "/daemons/daemon-a/work?after=9999", "daemon-a", nil, 200), "items")[0].(Object)
	if !wirejson.Same(first, second) {
		t.Fatal("different work")
	}
	path := "/spawns/" + key + "/consume"
	body := l.spawnConsume(first)
	initial := l.write(path, "daemon-a", "consume-shared-id", body, 200)
	if initial["grant_outcome"] != "granted" || !wirejson.ID(initial["launch_id"]) {
		t.Fatal(initial)
	}
	for _, request := range []string{"consume-shared-id", "consume-replay"} {
		got := l.write(path, "daemon-a", request, body, 200)
		if got["grant_outcome"] != "already_consumed" || got["launch_id"] != initial["launch_id"] {
			t.Fatal(got)
		}
	}
	body["daemon_instance_id"] = "instance-b"
	got := l.write(path, "daemon-a", "consume-shared-id", body, 200)
	if got["grant_outcome"] != "already_consumed" || got["launch_id"] != initial["launch_id"] {
		t.Fatal(got)
	}
	for table, row := range map[string]string{"collab_spawn": key, "collab_claim": wirejson.Str(body, "claim_id")} {
		var instance string
		if err := l.app.db.QueryRow("SELECT json_extract(data,'$.daemon_instance_id') FROM "+table+" WHERE id=?", row).Scan(&instance); err != nil || instance != "instance-a" {
			t.Fatal(table, instance, err)
		}
	}
	l.reopen()
	got = l.write(path, "daemon-a", "consume-shared-id", body, 200)
	if got["grant_outcome"] != "unknown" || got["launch_id"] != initial["launch_id"] {
		t.Fatal(got)
	}
}

func TestCollabL1ApprovedTicketExpiresBeforeConsumption(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	key, _, item := l.approvedSpawn()
	body := l.spawnConsume(item)
	path := l.space + "/spawns/" + key
	assertState := func(ticket string) {
		t.Helper()
		view := l.call("GET", path, l.worker, nil, 200)
		if view["state"] != "approved" || view["ticket_state"] != ticket || view["launch_state"] != "not_started" {
			t.Fatal(view)
		}
	}
	assertState("available")
	*l.now = l.now.Add(service.TokenTTL)
	// Reissue just the viewing credential so its expiry does not mask the ticket state.
	l.worker = wirejson.Str(l.write("/tokens", "daemon-a", "refresh-viewer", Object{
		"role": "worker", "space_id": l.space[len("/spaces/"):], "session_id": "terminal", "cwd": "/workspace/project",
		"attach_proof_hash": service.Digest([]byte("proof")),
	}, 200), "token")
	assertState("expired")
	l.write("/spawns/"+key+"/consume", "daemon-a", "expired-ticket", body, 403)
	l.reopen()
	l.worker = l.resignWorker("resign-expired-viewer")
	assertState("expired")
}

func TestCollabL1OperationalLogRedaction(t *testing.T) {
	l := newCollabL1(t)
	var buffer bytes.Buffer
	l.app.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	l.setup()
	key, _, item := l.approvedSpawn()
	body := l.spawnConsume(item)
	l.write("/spawns/"+key+"/consume", "daemon-a", "private-request-id", body, 200)
	l.call("GET", l.space, "private-forged-bearer", nil, 403)
	if _, err := l.app.db.Exec("DROP TABLE collab_token"); err != nil {
		t.Fatal(err)
	}
	l.call("GET", l.space, "private-storage-error-bearer", nil, 503)
	raw := buffer.String()
	for _, secret := range []string{l.router, l.worker, "daemon-a", "user-a", key, l.wakeClaim, "private-request-id",
		wirejson.Str(item, "approval_ticket"), "private-forged-bearer", "private-spawn-message", "/workspace/project", "/v1/collab", "approval_ticket", "Authorization", "no such table", "private-storage-error-bearer"} {
		if strings.Contains(raw, secret) {
			t.Fatal("sensitive value in log")
		}
	}
	for _, operation := range []string{"authenticate", "claim", "consume", "start"} {
		if !strings.Contains(raw, `"operation":"`+operation+`"`) {
			t.Fatal(operation)
		}
	}
	for _, field := range []string{"stage", "result", "reason", "elapsed_ms", "space_id_hash", "claim_id_hash", "spawn_id_hash", "daemon_id_hash", "request_id_hash"} {
		if !strings.Contains(raw, `"`+field+`":`) {
			t.Fatal(field)
		}
	}
}

type gatedCollabBody struct {
	reader  *bytes.Reader
	reading chan struct{}
	ready   chan struct{}
	once    sync.Once
}

func (b *gatedCollabBody) Read(p []byte) (int, error) {
	b.once.Do(func() {
		close(b.reading)
		<-b.ready
	})
	return b.reader.Read(p)
}

func TestCollabL1SlowBodyAndSpawnDeadline(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	key, _, item := l.approvedSpawn()
	payload := l.spawnConsume(item)
	payload["request_id"] = "slow-consume"
	body := &gatedCollabBody{reader: bytes.NewReader(wirejson.JSONBytes(payload)), reading: make(chan struct{}), ready: make(chan struct{})}
	r := httptest.NewRequest("POST", collabURL+"/spawns/"+key+"/consume", body)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer daemon-a")
	slow := httptest.NewRecorder()
	slowDone := make(chan struct{})
	shortDone := make(chan struct{})
	short := httptest.NewRecorder()
	var release sync.Once
	unblock := func() { release.Do(func() { close(body.ready) }) }
	go func() {
		defer close(slowDone)
		l.app.ServeHTTP(slow, r)
	}()
	defer func() { unblock(); <-slowDone }()
	select {
	case <-body.reading:
	case <-time.After(3 * time.Second):
		t.Fatal("consume did not read its request body")
	}

	shortReq := httptest.NewRequest("GET", collabURL+"/approvals", nil)
	shortReq.Header.Set("Authorization", "Bearer user-a")
	go func() {
		defer close(shortDone)
		l.app.ServeHTTP(short, shortReq)
	}()
	defer func() { unblock(); <-shortDone }()
	select {
	case <-shortDone:
		l.expect(short, 200)
	case <-time.After(3 * time.Second):
		t.Fatal("slow request body blocked a concurrent transaction")
	}
	// Closing the body gate synchronizes the clock update with the slow request.
	*l.now = l.now.Add(service.TokenTTL)
	unblock()
	<-slowDone
	l.expect(slow, 403)
	view := l.call("GET", "/approvals", "user-a", nil, 200)
	if len(wirejson.List(view, "items")) != 0 || strings.Contains(slow.Body.String(), "granted") {
		t.Fatal("expired consume granted")
	}
	var launchState string
	err := l.app.db.QueryRow("SELECT json_extract(data,'$.launch_state') FROM collab_spawn WHERE id=?", key).Scan(&launchState)
	if err != nil || launchState != "not_started" {
		t.Fatal(launchState, err)
	}
}

func TestCollabSpawnRequiresBackgroundCapability(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	_, _, item := l.approvedSpawn()
	const route = "/daemons/daemon-a/capabilities"
	caps := Object{"tools": []string{"codex"}, "visible_spawn": true, "orphan_reconcile": true}
	l.write(route, "daemon-a", "legacy-caps", Object{"capabilities": caps}, 200)
	claim := Object{"daemon_id": "daemon-a", "work_id": item["work_id"]}
	l.write("/claims", "daemon-a", "legacy-claim", claim, 409)

	caps["background_spawn"], caps["visible_spawn"] = true, false
	caps["orphan_reconcile"] = false
	l.write(route, "daemon-a", "no-reconcile-caps", Object{"capabilities": caps}, 200)
	l.write("/claims", "daemon-a", "no-reconcile-claim", claim, 409)

	caps["orphan_reconcile"] = true
	caps["unknown_capability"] = true
	l.write(route, "daemon-a", "unknown-caps", Object{"capabilities": caps}, 400)
	delete(caps, "unknown_capability")
	l.write(route, "daemon-a", "background-caps", Object{"capabilities": caps}, 200)
	l.write("/claims", "daemon-a", "background-claim", claim, 200)
}

func TestSpawnWakeupStartsOnApproval(t *testing.T) {
	l := newCollabL1(t)
	l.config.wakeup = true
	l.reopen()
	l.setup()
	hub := &l.app.collabHub
	before := hub.wakeup.attempts.Load()
	spawn := l.write(l.space+"/spawns", l.router, "wake-spawn", Object{
		"role": "reviewer", "cwd": "/workspace/project", "tool": "codex", "reason": "review",
	}, 202)
	if hub.wakeup.attempts.Load() != before {
		t.Fatal("pending approval is not available to the Daemon")
	}
	key := wirejson.Str(spawn, "spawn_id")
	view := l.call("GET", l.space+"/spawns/"+key, l.worker, nil, 200)
	path := "/approvals/" + key
	l.write(path, "user-a", "wake-approval", Object{"decision": "approve", "binding_hash": view["binding_hash"]}, 200)
	if hub.wakeup.attempts.Load() != before+1 || hub.wakeup.noPeer.Load() == 0 {
		t.Fatal("durable approval should attempt a hint even when the Daemon is offline")
	}
	l.write(path, "user-a", "wake-approval", Object{"decision": "approve", "binding_hash": view["binding_hash"]}, 200)
	if hub.wakeup.attempts.Load() != before+1 {
		t.Fatal("idempotent approval replay attempted a second hint")
	}
}
