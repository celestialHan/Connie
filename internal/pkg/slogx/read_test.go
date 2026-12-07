package slogx

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadLogsUsesPrivateFilesAndRedacts(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "logs")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"server.log.1": "{\"event\":\"http.listening\",\"time\":\"2026-11-01T09:00:00Z\",\"token\":\"SYNTHETIC-SECRET\"}\n",
		"daemon.log":   "{\"event\":\"daemon.ready\",\"time\":\"2026-11-01T10:00:00Z\",\"reason\":\"SYNTHETIC-SECRET\"}\n",
		"server.log": "SYNTHETIC-SECRET\n" + `{"event":"im.reply_failed","provider":"feishu","time":"2026-11-01T11:00:00Z","reason":"rate_limited","http_status":400,` +
			`"reply_id_hash":"sha256:` + strings.Repeat("c", 64) + `","message_id":"om_private","error":"SYNTHETIC-SECRET"}` + "\n",
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := ReadLogs(context.Background(), home, "all", 3, false, nil)
	if err != nil || len(entries) != 3 || entries[0]["event"] != "http.listening" || entries[1]["event"] != "daemon.ready" ||
		entries[2]["event"] != "im.reply_failed" {
		t.Fatalf("unexpected entries: %v (%v)", entries, err)
	}
	serialized, err := json.Marshal(entries)
	if err != nil || strings.Contains(string(serialized), "SYNTHETIC-SECRET") || strings.Contains(string(serialized), "om_private") {
		t.Fatalf("unsafe serialized entries: %s (%v)", serialized, err)
	}
	server, err := ReadLogs(context.Background(), home, "server", 1, false, nil)
	if err != nil || len(server) != 1 || server[0]["provider"] != "feishu" || server[0]["reason"] != "rate_limited" || server[0]["http_status"] != 400 ||
		server[0]["reply_id_hash"] != "sha256:"+strings.Repeat("c", 64) {
		t.Fatalf("unexpected filtered Server entries: %v (%v)", server, err)
	}
	path := filepath.Join(dir, "daemon.log")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("server.log", path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLogs(context.Background(), home, "daemon", 1, false, nil); err == nil {
		t.Fatal("read a symlinked log")
	}
}

func TestSafeLogPreservesHashedCorrelationFields(t *testing.T) {
	task := "sha256:" + strings.Repeat("a", 64)
	message := "sha256:" + strings.Repeat("b", 64)
	entry := safeLog("server", []byte(`{"task_id_hash":"`+task+`","message_id_hash":"`+message+`","event_seq":7,"task_id":"private"}`))
	if entry["task_id_hash"] != task || entry["message_id_hash"] != message || entry["event_seq"] != int64(7) {
		t.Fatalf("missing correlation fields: %v", entry)
	}
	if _, ok := entry["task_id"]; ok {
		t.Fatal("retained raw task ID")
	}
	entry = safeLog("server", []byte(`{"task_id_hash":"private","message_id_hash":"sha256:short","event_seq":"7"}`))
	if len(entry) != 2 {
		t.Fatalf("retained malformed correlation fields: %v", entry)
	}
}

func TestSafeLogPreservesDaemonConnectionStop(t *testing.T) {
	for _, reason := range []string{"denied", "daemon_replaced", "credential_expired"} {
		line := []byte(`{"event":"daemon.presence_stopped","reason":"` + reason + `","token":"private","url":"private"}`)
		entry := safeLog("daemon", line)
		if entry["event"] != "daemon.presence_stopped" || entry["reason"] != reason || len(entry) != 3 {
			t.Fatalf("unexpected connection log: %v", entry)
		}
	}
}

func TestSafeLogPreservesCooperativeReminderEvents(t *testing.T) {
	for _, event := range []string{"cooperative.inbox_unavailable", "cooperative.delivery_unconfirmed"} {
		raw, err := json.Marshal(map[string]string{"event": event, "level": "WARN", "text": "private", "path": "private"})
		if err != nil {
			t.Fatal(err)
		}
		entry := safeLog("daemon", raw)
		if entry["event"] != event || entry["level"] != "WARN" || len(entry) != 3 {
			t.Fatalf("unexpected reminder log: %v", entry)
		}
	}
}

func TestSafeLogPreservesWakeupEvents(t *testing.T) {
	for _, scenario := range []struct{ component, event, level string }{
		{"daemon", "daemon.wakeup_received", "DEBUG"},
		{"daemon", "daemon.wakeup_invalid", "WARN"},
		{"server", "daemon.wakeup_write_failed", "DEBUG"},
	} {
		raw, err := json.Marshal(map[string]string{
			"event": scenario.event, "level": scenario.level, "token": "private",
			"headers": "private", "url": "private", "payload": "private", "client_address": "private",
		})
		if err != nil {
			t.Fatal(err)
		}
		entry := safeLog(scenario.component, raw)
		if entry["event"] != scenario.event || entry["level"] != scenario.level || len(entry) != 3 {
			t.Fatalf("unexpected wakeup log: %v", entry)
		}
	}
}
