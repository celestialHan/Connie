package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connie/internal/local/collabclient"
	"connie/internal/pkg/slogx"
	"connie/internal/pkg/wirejson"
	"connie/tests/integration/testserver"
	"github.com/gorilla/websocket"
)

func TestPresenceRetryDelayIsBounded(t *testing.T) {
	for attempt := range 12 {
		base := min(30*time.Second, time.Second<<attempt)
		lower := max(time.Second, base*4/5)
		upper := min(30*time.Second, base*6/5)
		for range 20 {
			if delay := presenceRetryDelay(attempt); delay < lower || delay > upper {
				t.Fatalf("attempt %d: delay %v outside [%v, %v]", attempt, delay, lower, upper)
			}
		}
	}
}

func TestPresenceNegotiationReconnectAndStop(t *testing.T) {
	listener := testserver.NewPipeListener()
	frames := make(chan *websocket.Conn, 2)
	upgrader := websocket.Upgrader{}
	var attempts atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(wirejson.WakeupVersionHeader) != "1" || r.Header.Get("Authorization") != "Bearer daemon-test" {
			t.Error("missing version or daemon authorization")
		}
		headers := http.Header{}
		if attempts.Add(1) == 1 {
			headers.Set(wirejson.WakeupVersionHeader, wirejson.WakeupVersion)
		}
		conn, err := upgrader.Upgrade(w, r, headers)
		if err != nil {
			t.Error(err)
			return
		}
		frames <- conn
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	d := &Daemon{ID: "daemon-a", Token: "daemon-test", HTTP: collabclient.NewWithClient("http://connie.invalid", nil)}
	dialer := websocket.Dialer{NetDialContext: listener.DialContext, HandshakeTimeout: time.Second}
	scans := make(chan struct{}, 8)
	home := t.TempDir()
	logDir := filepath.Join(home, "logs")
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(logDir, 0700); err != nil {
		t.Fatal(err)
	}
	logFile := &slogx.ManagedLog{Path: filepath.Join(logDir, "daemon.log")}
	logger := slog.New(slog.NewJSONHandler(logFile, &slog.HandlerOptions{Level: slog.LevelDebug}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.maintainPresence(ctx, logger, &dialer, func() { scans <- struct{}{} })
	}()
	nextScan := func() {
		t.Helper()
		select {
		case <-scans:
		case <-ctx.Done():
			t.Fatal("scan was not requested")
		}
	}
	nextConn := func() *websocket.Conn {
		t.Helper()
		select {
		case conn := <-frames:
			t.Cleanup(func() { _ = conn.Close() })
			_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
			return conn
		case <-ctx.Done():
			t.Fatal("no upgraded connection")
			return nil
		}
	}
	first := nextConn()
	nextScan() // Initial connect.
	for _, frame := range []string{
		`{"type":"other"}`, `{"type":"work_available","id":"x"}`, `{"type":"work_available","type":"work_available"}`, `invalid`,
		wirejson.WorkAvailable,
	} {
		if err := first.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	nextScan()
	// The reader should reject this frame and reconnect even though the
	// HTTP scheduler has received no work from it.
	go func() { _ = first.WriteMessage(websocket.TextMessage, make([]byte, 1025)) }()
	_ = first.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err := first.ReadMessage()
	if !websocket.IsCloseError(err, websocket.CloseMessageTooBig) {
		t.Fatalf("oversized frame closed with %v", err)
	}
	second := nextConn()
	nextScan() // Reconnect without version confirmation still requests a scan.
	if err := second.WriteMessage(websocket.TextMessage, []byte(wirejson.WorkAvailable)); err != nil {
		t.Fatal(err)
	}
	if err := second.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4002, "daemon_replaced"), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	_ = second.SetReadDeadline(time.Now().Add(time.Second))
	_, _, _ = second.ReadMessage()
	select {
	case <-done:
		if ctx.Err() != nil || len(scans) != 0 || attempts.Load() != 2 {
			t.Fatal("unexpected scan or reconnect after an unconfirmed hint or replacement")
		}
	case <-ctx.Done():
		t.Fatal("replacement did not stop reconnects")
	}
	raw, err := os.ReadFile(logFile.Path)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := slogx.ReadLogs(ctx, home, "daemon", 10, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	for event, level := range map[string]string{"daemon.wakeup_invalid": "WARN", "daemon.wakeup_received": "DEBUG"} {
		if strings.Count(string(raw), `"event":"`+event+`"`) != 1 {
			t.Fatalf("expected one raw %s event: %s", event, raw)
		}
		found := false
		for _, entry := range entries {
			if entry["event"] == event && entry["level"] == level {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing %s %s in connie logs reader: %v", level, event, entries)
		}
	}
}
