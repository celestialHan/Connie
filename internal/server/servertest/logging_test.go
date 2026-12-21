package servertest

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connie/internal/server"
	"connie/internal/server/handler"
	"connie/internal/server/model"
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

func TestLoggingWorkbenchInvalidRename(t *testing.T) {
	l := newCollabL1(t)
	l.setup()
	var logs bytes.Buffer
	l.app.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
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
	l.app.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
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
	l.app.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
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
	api := &handler.API{Logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	unicodeID := "task-e\u0301-任务"
	secretID := secret
	longID := strings.Repeat("界", 341) + "x"
	api.Log(slog.LevelInfo, "feishu.accepted", model.LogLink{
		Task: "task-1", Message: unicodeID, Executor: longID,
		Agent: secretID, Thread: "thread-1",
	})
	want := Object{
		"msg":          "feishu.accepted",
		"task_id_hash": "sha256:7afaa346b4bf92bf9dc21e9ae809887412a86beb766842e99df7fee6573a4781",
	}
	for key, id := range map[string]string{
		"message_id": unicodeID, "executor_id": longID, "agent_id": secretID,
		"threadId": "thread-1",
	} {
		want[key+"_hash"] = logFingerprint(id)
	}
	requireLog(t, &logs, want)
	forbidLog(t, &logs, `"message_id"`, `"executor_id"`, `"agent_id"`, unicodeID, longID, secret)

	logs.Reset()
	api.Log(slog.LevelInfo, "feishu.accepted", model.LogLink{Message: longID + "x", Agent: "\xff"})
	requireLog(t, &logs, Object{"msg": "feishu.accepted"})
	forbidLog(t, &logs, `"task_id_hash"`, `"message_id_hash"`, `"agent_id_hash"`, `"event_seq"`)
}

func TestLoggingStartupFailureRedactsDatabasePath(t *testing.T) {
	var logs bytes.Buffer
	opts := Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	r := newTestServer(t, opts)
	dir := t.TempDir()
	badPath := filepath.Join(dir, "SYNTHETIC-PRIVATE-DB-PATH")
	if err := os.Mkdir(badPath, 0700); err != nil {
		t.Fatal(err)
	}
	if app, err := server.Open(r.registry, badPath, r.messageAttachments, opts); err == nil {
		app.Close()
		t.Fatal("expected SQLite initialization to fail")
	}
	requireLog(t, &logs, Object{"msg": "server.start_failed", "reason": "sqlite_initialize"})
	requireLog(t, &logs, Object{"msg": "sqlite.transaction_failed", "reason": "begin"})
	forbidLog(t, &logs, "SYNTHETIC-PRIVATE-DB-PATH")
}

func TestLoggingFeishuVerification(t *testing.T) {
	var logs bytes.Buffer
	now := time.Unix(1700000000, 0)
	r := newTestServer(t, Options{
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

func TestLoggingDaemonUpgradeRejectionRedactsHandshake(t *testing.T) {
	var logs bytes.Buffer
	r := newTestServer(t, Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	const daemon, token, query = "SYNTHETIC-DAEMON-ID", "SYNTHETIC-DAEMON-BEARER", "SYNTHETIC-QUERY-CREDENTIAL"
	r.registry[rules.Digest([]byte(token))] = Object{"role": "daemon", "daemon_id": daemon}
	r.expect(r.request("GET", collabURL+"/daemons/"+daemon+"/connect?token="+query, token, "", nil), 400)
	requireLog(t, &logs, Object{
		"event": "collab.request", "operation": "connect", "stage": "upgrade", "result": "rejected",
		"reason": "invalid_request", "http_status": float64(400), "daemon_id_hash": logFingerprint(daemon),
	})
	forbidLog(t, &logs, token, query, daemon, `"daemon_id"`, `"Authorization"`)
}
