package handler

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/httpx"
	"connie/internal/server/model"
	"connie/internal/server/service"
)

func requireLog(t *testing.T, logs *bytes.Buffer, want Object) {
	t.Helper()
	var found bool
	for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
		var got Object
		if err := json.Unmarshal(line, &got); err != nil {
			t.Fatalf("invalid JSON log: %v", err)
		}
		if got["time"] == nil || got["level"] == nil || got["msg"] == nil {
			t.Fatal("missing standard log fields")
		}
		if got["component"] != "server" || got["event"] != got["msg"] {
			t.Fatal("missing or inconsistent server event fields")
		}
		for _, key := range []string{"task_id", "message_id", "executor_id", "agent_id", "threadId", "turnId"} {
			if _, exists := got[key]; exists {
				t.Errorf("unsuffixed identifier key %s appeared in logs", key)
			}
		}
		matched := true
		for key, value := range want {
			if got[key] != value {
				matched = false
			}
		}
		found = found || matched
	}
	if !found {
		t.Fatalf("missing log with fields %v", want)
	}
}

func forbidLog(t *testing.T, logs *bytes.Buffer, secrets ...string) {
	t.Helper()
	for i, secret := range secrets {
		if bytes.Contains(logs.Bytes(), []byte(secret)) {
			t.Errorf("synthetic secret at index %d appeared in logs", i)
		}
	}
}

func logFingerprint(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func TestLogFailureInvalidDisplayName(t *testing.T) {
	level, reason, status := httpx.LogFailure(model.InvalidDisplayName)
	if level != slog.LevelWarn || reason != "invalid_display_name" || status != http.StatusBadRequest {
		t.Fatalf("httpx.LogFailure(model.InvalidDisplayName) = (%s, %q, %d), want (WARN, invalid_display_name, 400)", level, reason, status)
	}
}

func TestLoggingWorkbenchInvalidRename(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	var logs bytes.Buffer
	l.app.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	const invalidName = "/SYNTHETIC-PRIVATE-SESSION-NAME"
	for _, tc := range []struct{ target, path, name string }{
		{"Router", "/router/rename", ""},
		{"Worker", "/workers/" + l.workerID + "/rename", invalidName},
	} {
		t.Run(tc.target, func(t *testing.T) {
			logs.Reset()
			got := l.write("/workbench"+l.space+tc.path, "user-a", "invalid-rename",
				Object{"session_name": tc.name}, http.StatusBadRequest)
			if got["code"] != "invalid_display_name" {
				t.Fatal(got)
			}
			requireLog(t, &logs, Object{
				"event": "collab.request", "operation": "write", "stage": "transaction", "result": "rejected",
				"level": "WARN", "reason": "invalid_display_name", "http_status": float64(http.StatusBadRequest),
			})
			forbidLog(t, &logs, invalidName, `"session_name"`, "user-a", `"Authorization"`)
		})
	}
}

func TestLoggingMessageAttachmentCleanupFailed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires directory permissions to restrict file removal")
	}
	l := newCollabL1(t)
	l.setup()
	var logs bytes.Buffer
	l.app.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	const token = "user-a"
	const pngBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jX1cAAAAASUVORK5CYII="
	png, err := base64.StdEncoding.DecodeString(pngBase64)
	if err != nil {
		t.Fatal(err)
	}
	send := func(image []byte, status int) {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.WriteField("message", `{"request_id":"image-cleanup"}`); err != nil {
			t.Fatal(err)
		}
		part, err := writer.CreateFormFile("images", "private.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(image); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		path := collabURL + "/workbench" + l.space + "/messages"
		l.expect(l.request(http.MethodPost, path, token, writer.FormDataContentType(), body.Bytes()), status)
	}
	readImages := func() []os.DirEntry {
		t.Helper()
		entries, err := os.ReadDir(l.messageAttachments)
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}

	send(png, http.StatusAccepted)
	forbidLog(t, &logs, "message_attachment.cleanup_failed")
	entries := readImages()
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "attachment-") {
		t.Fatalf("expected one retained image, got %v", entries)
	}
	retained := entries[0].Name()
	t.Cleanup(func() {
		if err := os.Chmod(l.messageAttachments, 0700); err != nil {
			t.Error(err)
		}
	})

	logs.Reset()
	var staged string
	l.app.logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			// The authentication record is written synchronously after staging.
			if len(groups) == 0 && attr.Key == "stage" && attr.Value.String() == "authenticate" && staged == "" {
				for _, entry := range readImages() {
					if entry.Name() == retained || !strings.HasPrefix(entry.Name(), "attachment-") {
						continue
					}
					info, err := entry.Info()
					if err != nil {
						t.Fatal(err)
					}
					if !info.Mode().IsRegular() || info.Mode().Perm() != 0400 {
						t.Fatalf("unexpected staged image mode %v", info.Mode())
					}
					if err := os.Chmod(l.messageAttachments, 0555); err != nil {
						t.Fatal(err)
					}
					staged = entry.Name()
					break
				}
			}
			return attr
		},
	}))
	updatedPNG := append(bytes.Clone(png), 0)
	send(updatedPNG, http.StatusConflict)
	if staged == "" {
		t.Fatal("conflicting request did not stage a new image")
	}
	if _, err := os.Stat(filepath.Join(l.messageAttachments, staged)); err != nil {
		t.Fatalf("staged image did not survive cleanup: %v", err)
	}
	requireLog(t, &logs, Object{
		"event": "message_attachment.cleanup_failed", "msg": "message_attachment.cleanup_failed",
		"level": "ERROR", "component": "server",
	})
	forbidLog(t, &logs, l.messageAttachments, staged, "attachment-", "permission denied", token, "private.png",
		string(png), string(updatedPNG), pngBase64, base64.StdEncoding.EncodeToString(updatedPNG))
}

func TestLoggingIDFingerprints(t *testing.T) {
	var logs bytes.Buffer
	const secret = "SYNTH_UNKNOWN_PRIVATE_ID"
	s := &Server{logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	unicodeID := "task-e\u0301-任务"
	secretID := secret
	longID := strings.Repeat("界", 341) + "x"
	httpx.Log(s.logger, slog.LevelInfo, "dispatch.accepted", httpx.Link{
		Task: "task-1", Message: unicodeID, Executor: longID,
		Agent: secretID, Thread: "thread-1", Turn: "turn-1",
	})
	want := Object{
		"msg":          "dispatch.accepted",
		"task_id_hash": "sha256:7afaa346b4bf92bf9dc21e9ae809887412a86beb766842e99df7fee6573a4781",
	}
	for key, id := range map[string]string{
		"message_id": unicodeID, "executor_id": longID, "agent_id": secretID,
		"threadId": "thread-1", "turnId": "turn-1",
	} {
		want[key+"_hash"] = logFingerprint(id)
	}
	requireLog(t, &logs, want)
	forbidLog(t, &logs, `"message_id"`, `"executor_id"`, `"agent_id"`, unicodeID, longID, secret)

	logs.Reset()
	httpx.Log(s.logger, slog.LevelInfo, "dispatch.accepted", httpx.Link{Message: longID + "x", Agent: "\xff"})
	requireLog(t, &logs, Object{"msg": "dispatch.accepted"})
	forbidLog(t, &logs, `"task_id_hash"`, `"message_id_hash"`, `"agent_id_hash"`, `"event_seq"`)
	for _, seq := range []int64{-1, maxSafe + 1} {
		logs.Reset()
		httpx.Log(s.logger, slog.LevelInfo, "sync.accepted", httpx.Link{Seq: seq})
		forbidLog(t, &logs, `"event_seq"`)
	}
}

func TestLoggingTaskAndArtifactPaths(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	d := fixtureEnvelope(t, "msg-dispatch-2")
	const instruction = "SYNTHETIC-INSTRUCTION-PASSWORD"
	const authRef = "SYNTHETIC-PRIVATE-CONFIG"
	d.Payload["instruction"], d.Payload["authorization_ref"] = instruction, authRef
	d.Payload["content_hash"] = model.DispatchHash(d.Payload)
	now := time.Unix(1700000000, 0)
	sender := &countingSender{}
	opts := Options{Logger: logger, Sender: sender, Now: func() time.Time { return now }}
	t.Run("approval and execution", func(t *testing.T) {
		r := newTestServer(t, d, true, opts)
		r.expect(r.request("POST", "/fixture/feishu", "SYNTHETIC-BAD-BEARER", "application/json", wirejson.JSONBytes(d)), 401)
		r.expect(r.request("POST", "/v1/events", "executor", "application/json", []byte(`{"password":"SYNTHETIC-SCHEMA-PASSWORD"}`)), 400)
		bad := message(d, "dispatch", "bad-hash", d.Payload)
		bad.Payload["instruction"] = "SYNTHETIC-BAD-INSTRUCTION"
		r.ingress(bad, 422)
		view := decodeTaskView(t, r.ingress(d, 200))
		r.ingress(callback(d, view, "approve", "approve"), 200)
		r.poll("dispatch")
		r.post("/v1/events", "executor", accepted(d), 200)
		sync := message(d, "sync", "disconnected", Object{
			"event_seq": 2, "last_event_seq": 1, "execution_state": "unknown",
			"threadId": "thread-demo", "turnId": "turn-demo",
		})
		r.post("/v1/events", "executor", sync, 200)
		invalidSync := message(d, "sync", "disconnected-conflict", sync.Payload)
		invalidSync.Payload["last_event_seq"] = 2
		r.post("/v1/events", "executor", invalidSync, 409)
		r.ingress(cancelMessage(d, "cancel"), 200)
		status := message(d, "status", "revoked", Object{
			"event_seq": 2, "execution_state": "cancelled", "evidence": "start_revoked",
		})
		r.post("/v1/events", "executor", status, 200)

		const fileBytes = "SYNTHETIC-FILE-BYTES"
		sum := sha256.Sum256([]byte(fileBytes))
		manifest := message(d, "artifact_manifest", "manifest", Object{
			"artifact_id": "output", "size": len(fileBytes), "type": "text/plain",
			"hash": hex.EncodeToString(sum[:]), "local_ref": "SYNTHETIC-PRIVATE-LOCAL-REF",
		})
		r.post("/v1/artifacts/manifest", "executor", manifest, 204)
		oversize := message(d, "artifact_manifest", "oversize", manifest.Payload)
		oversize.Payload["size"] = model.MaxArtifact + 1
		r.post("/v1/artifacts/manifest", "executor", oversize, 413)
		upload := "/v1/artifacts/task-2/output"
		r.expect(r.request("PUT", upload, "executor", "application/octet-stream", []byte("SYNTHETIC-SHORT")), 422)
		wrongBytes := strings.Repeat("X", len(fileBytes))
		r.expect(r.request("PUT", upload, "executor", "application/octet-stream", []byte(wrongBytes)), 422)
		r.expect(r.request("PUT", upload, "executor", "application/octet-stream", []byte(fileBytes)), 204)
		result := message(d, "result", "result", Object{
			"event_seq": 3, "execution_state": "cancelled", "evidence": "start_revoked",
			"summary": "SYNTHETIC-PRIVATE-SUMMARY", "artifact_ids": []string{"output"},
		})
		result.Payload["content_hash"] = strings.Repeat("0", 64)
		r.post("/v1/events", "executor", result, 409)
		result.Payload["content_hash"] = d.Payload["content_hash"]
		r.post("/v1/events", "executor", result, 200)
		r.reopen()
		r.post("/v1/events", "executor", result, 200)
		if sender.calls != 1 {
			t.Fatalf("sender called %d times", sender.calls)
		}
		forbidLog(t, &logs, instruction, authRef, "SYNTHETIC-BAD-BEARER", "SYNTHETIC-SCHEMA-PASSWORD",
			"SYNTHETIC-BAD-INSTRUCTION", fileBytes, wrongBytes, "SYNTHETIC-SHORT",
			"SYNTHETIC-PRIVATE-LOCAL-REF", "SYNTHETIC-PRIVATE-SUMMARY", hex.EncodeToString(sum[:]), "Bearer ", `"fixture"`, `"executor"`)
	})
	for _, decision := range []string{"deny", "expired"} {
		t.Run(decision, func(t *testing.T) {
			r := newTestServer(t, d, true, opts)
			view := decodeTaskView(t, r.ingress(d, 200))
			if decision == "expired" {
				now = now.Add(2 * time.Second)
				r.ingress(callback(d, view, "late", "approve"), 410)
			} else {
				r.ingress(callback(d, view, "deny", "deny"), 200)
			}
		})
	}
	for _, want := range []Object{
		{"msg": "fixture.rejected", "level": "WARN", "reason": "unauthorized"},
		{"msg": "event.rejected", "reason": "invalid_request", "executor_id_hash": logFingerprint("pc-1")},
		{"msg": "dispatch.rejected", "reason": "invalid_hash", "task_id_hash": logFingerprint("task-2")},
		{"msg": "dispatch.accepted", "task_id_hash": logFingerprint("task-2"), "message_id_hash": logFingerprint(d.MessageID), "executor_id_hash": logFingerprint("pc-1"), "agent_id_hash": logFingerprint("codex-1")},
		{"msg": "confirmation.approve", "message_id_hash": logFingerprint("msg-approve")},
		{"msg": "confirmation.deny", "message_id_hash": logFingerprint("msg-deny")},
		{"msg": "confirmation.expired", "message_id_hash": logFingerprint("msg-late")},
		{"msg": "poll.message", "task_id_hash": logFingerprint("task-2")},
		{"msg": "cancel_request.accepted", "task_id_hash": logFingerprint("task-2")},
		{"msg": "status.accepted", "evidence": "start_revoked", "event_seq": float64(2)},
		{"msg": "sync.accepted", "execution_state": "unknown", "threadId_hash": logFingerprint("thread-demo"), "turnId_hash": logFingerprint("turn-demo"), "event_seq": float64(2)},
		{"msg": "sync.rejected", "reason": "conflict", "execution_state": "unknown", "message_id_hash": logFingerprint("msg-disconnected-conflict")},
		{"msg": "artifact_upload.rejected", "reason": "artifact_size_mismatch", "task_id_hash": logFingerprint("task-2")},
		{"msg": "artifact_upload.rejected", "reason": "artifact_hash_mismatch", "agent_id_hash": logFingerprint("codex-1")},
		{"msg": "artifact_upload.accepted", "published": true},
		{"msg": "artifact_manifest.rejected", "reason": "artifact_size_limit"},
		{"msg": "result.rejected", "reason": "hash_conflict", "http_status": float64(409)},
		{"msg": "result.accepted", "evidence": "start_revoked", "event_seq": float64(3), "message_id_hash": logFingerprint("msg-result")},
		{"msg": "reply.unknown", "level": "WARN", "message_id_hash": logFingerprint("msg-result")},
		{"msg": "reply.replay_suppressed", "task_id_hash": logFingerprint("task-2")},
		{"msg": "server.restarted"},
		{"msg": "sqlite.ready", "existing": true},
	} {
		requireLog(t, &logs, want)
	}
}

func TestLoggingMockRouteRejections(t *testing.T) {
	var logs bytes.Buffer
	d := fixtureEnvelope(t, "msg-dispatch-2")
	r := newTestServer(t, d, false, Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	const pollPath = "/v1/poll?executor_id=pc-1&agent_id=codex-1"

	logs.Reset()
	r.expect(r.request(http.MethodGet, pollPath, "executor", "", nil), http.StatusOK)
	requireLog(t, &logs, Object{"event": "poll.accepted"})

	r.config.mock = false
	r.reopen()
	for _, request := range []struct {
		name, method, path, token, media string
		body                             []byte
		forbidden                        []string
	}{
		{"poll", http.MethodGet, pollPath, "executor", "", nil, []string{"poll.accepted", "poll.rejected"}},
		{"events", http.MethodPost, "/v1/events", "executor", "application/json", wirejson.JSONBytes(accepted(d)), []string{"event.rejected", "status.rejected"}},
		{"artifact", http.MethodGet, "/v1/artifacts/task-2/seed", "executor", "", nil, []string{"artifact_download.rejected"}},
		{"fixture", http.MethodPost, "/fixture/feishu", "fixture", "application/json", wirejson.JSONBytes(d), []string{"fixture.rejected", "dispatch.rejected"}},
	} {
		t.Run(request.name, func(t *testing.T) {
			logs.Reset()
			w := r.request(request.method, request.path, request.token, request.media, request.body)
			if w.Code != http.StatusNotFound {
				t.Fatalf("expected HTTP 404, got %d: %s", w.Code, w.Body.String())
			}
			requireLog(t, &logs, Object{"event": "http.rejected", "reason": "not_found", "http_status": float64(404)})
			forbidLog(t, &logs, request.forbidden...)
		})
	}
}

type failingLogRouter struct{}

func (failingLogRouter) Route(envelope Envelope, source model.Source) (Envelope, error) {
	return Envelope{}, errors.New("SYNTHETIC-ROUTER-ERROR-PASSWORD")
}

func TestLoggingInternalFailuresAndUnsafeIDs(t *testing.T) {
	var logs bytes.Buffer
	opts := Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil)), Router: failingLogRouter{}}
	d := fixtureEnvelope(t, "msg-dispatch-2")
	d.MessageID = "SYNTHETIC-UNSAFE-ID\nvalue"
	r := newTestServer(t, d, false, opts)
	r.ingress(d, 503)
	requireLog(t, &logs, Object{"msg": "dispatch.rejected", "level": "ERROR", "reason": "internal_error", "task_id_hash": logFingerprint("task-2")})
	dir := t.TempDir()
	badPath := filepath.Join(dir, "SYNTHETIC-PRIVATE-DB-PATH")
	if err := os.Mkdir(badPath, 0700); err != nil {
		t.Fatal(err)
	}
	if app, err := Open(r.config, badPath, r.dir, r.messageAttachments, opts); err == nil {
		app.Close()
		t.Fatal("expected SQLite initialization to fail")
	}
	requireLog(t, &logs, Object{"msg": "server.start_failed", "reason": "sqlite_initialize"})
	requireLog(t, &logs, Object{"msg": "sqlite.transaction_failed", "reason": "begin"})
	forbidLog(t, &logs, "SYNTHETIC-ROUTER-ERROR-PASSWORD", "SYNTHETIC-UNSAFE-ID", "SYNTHETIC-PRIVATE-DB-PATH")
}

func TestLoggingFeishuVerification(t *testing.T) {
	var logs bytes.Buffer
	now := time.Unix(1700000000, 0)
	r := newTestServer(t, fixtureEnvelope(t, "msg-dispatch-2"), false, Options{
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)), Now: func() time.Time { return now },
		FeishuApps: map[string]FeishuApp{"cli_test": {EncryptKey: feishuTestKey, VerificationToken: "test-token", TenantKey: "tenant-1"}},
	})
	const nonce = "SYNTHETIC-NONCE"
	const content = "SYNTHETIC-FEISHU-CONTENT"
	const card = "SYNTHETIC-RAW-CARD"
	const wrongToken = "SYNTHETIC-WRONG-TOKEN"
	body := strings.Replace(feishuPlain, "hello", content, 1)
	badBody := strings.Replace(body, "test-token", wrongToken, 1)
	if _, err := r.app.VerifyFeishu("cli_test", feishuRequest(badBody, feishuTestStamp, nonce, "")); err != forbidden {
		t.Fatal("expected token rejection")
	}
	badSignature := strings.Repeat("a", 64)
	if _, err := r.app.VerifyFeishu("cli_test", feishuRequest(card, feishuTestStamp, nonce, badSignature)); err != forbidden {
		t.Fatal("expected signature rejection")
	}
	req := feishuRequest(body, feishuTestStamp, nonce, "")
	if _, err := r.app.VerifyFeishu("cli_test", req); err != nil {
		t.Fatal(err)
	}
	if _, err := r.app.VerifyFeishu("cli_test", feishuRequest(body, feishuTestStamp, nonce, "")); err != conflict {
		t.Fatal("expected replay rejection")
	}
	for _, want := range []Object{
		{"msg": "feishu.rejected", "reason": "token_mismatch", "level": "WARN"},
		{"msg": "feishu.rejected", "reason": "signature_invalid"},
		{"msg": "feishu.accepted", "message_id_hash": logFingerprint("om_1")},
		{"msg": "feishu.rejected", "reason": "nonce_replay", "message_id_hash": logFingerprint("om_1")},
	} {
		requireLog(t, &logs, want)
	}
	forbidLog(t, &logs, nonce, content, card, wrongToken, badSignature, feishuTestKey, "test-token", req.Header.Get("X-Lark-Signature"))
}

type sentLogSender struct{}

func (sentLogSender) Outcome(source model.Source, result Envelope) string { return "sent" }

func TestLoggingReplySent(t *testing.T) {
	var logs bytes.Buffer
	d := fixtureEnvelope(t, "msg-dispatch-2")
	r := newTestServer(t, d, false, Options{
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)), Sender: sentLogSender{},
	})
	r.ingress(d, 200)
	r.post("/v1/events", "executor", accepted(d), 200)
	result := message(d, "result", "sent", Object{
		"event_seq": 2, "execution_state": "succeeded", "evidence": "completed",
		"threadId": "thread-demo", "turnId": "turn-demo",
		"summary": "SYNTHETIC-SENT-REPLY", "artifact_ids": []string{},
	})
	r.post("/v1/events", "executor", result, 200)
	requireLog(t, &logs, Object{"msg": "reply.sent", "level": "INFO", "message_id_hash": logFingerprint("msg-sent"), "turnId_hash": logFingerprint("turn-demo")})
	forbidLog(t, &logs, "SYNTHETIC-SENT-REPLY", "original-reply")
}

func TestLoggingDaemonUpgradeRejectionRedactsHandshake(t *testing.T) {
	var logs bytes.Buffer
	r := newTestServer(t, fixtureEnvelope(t, "msg-dispatch-2"), false, Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	const daemon, token, query = "SYNTHETIC-DAEMON-ID", "SYNTHETIC-DAEMON-BEARER", "SYNTHETIC-QUERY-CREDENTIAL"
	r.app.config.collab[service.Digest([]byte(token))] = Object{"role": "daemon", "daemon_id": daemon}
	r.expect(r.request("GET", collabURL+"/daemons/"+daemon+"/connect?token="+query, token, "", nil), 400)
	requireLog(t, &logs, Object{
		"event": "collab.request", "operation": "connect", "stage": "upgrade", "result": "rejected",
		"reason": "invalid_request", "http_status": float64(400), "daemon_id_hash": logFingerprint(daemon),
	})
	forbidLog(t, &logs, token, query, daemon, `"daemon_id"`, `"Authorization"`)
}
