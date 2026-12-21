package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestAuthenticationAndPrivateSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "connie-ipc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "c.sock")
	server, listener, err := Listen(path, "private-token", func(ctx context.Context, body json.RawMessage) (any, int) { return body, 200 })
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skipf("Unix socket unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go server.Serve(listener)
	var reply map[string]string
	if err := Call(t.Context(), path, "wrong", map[string]string{"op": "status"}, &reply); err == nil {
		t.Fatal("accepted wrong token")
	}
	if err := Call(t.Context(), path, "private-token", map[string]string{"op": "status"}, &reply); err != nil || reply["op"] != "status" {
		t.Fatalf("valid request: %v, %v", reply, err)
	}
	if _, err := CallSession(t.Context(), path, "wrong", SessionRequest{Operation: "context"}); err == nil {
		t.Fatal("accepted wrong session bearer")
	}
	result, err := CallSession(t.Context(), path, "private-token", SessionRequest{Operation: "send", Text: strings.Repeat("x", Limit+1)})
	if err != nil || result["op"] != "session" {
		t.Fatalf("session envelope: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err = os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if CheckSocket(link) == nil {
		t.Fatal("accepted symlink")
	}
	if err = os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if CheckSocket(path) == nil {
		t.Fatal("accepted non-private permissions")
	}
}

func TestRejectsSymlinkParent(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	_, listener, err := Listen(filepath.Join(link, "control"), "token", nil)
	if err == nil || listener != nil {
		t.Fatal("accepted symlink parent")
	}
	var netErr *net.OpError
	if errors.As(err, &netErr) {
		t.Fatalf("invalid path was passed to socket API: %v", err)
	}
}

func TestBearerValidationWithoutListening(t *testing.T) {
	calls := 0
	handler := authenticatedHandler("control-token", func(ctx context.Context, raw json.RawMessage) (any, int) {
		calls++
		return map[string]bool{"ok": true}, 200
	}, nil, nil)
	for _, test := range []struct {
		headers    []string
		path, body string
		status     int
	}{
		{nil, "/control", `{"op":"status"}`, 403},
		{[]string{"Bearer incorrect"}, "/control", `{"op":"status"}`, 403},
		{[]string{"Bearer control-token", "Bearer control-token"}, "/control", `{"op":"status"}`, 403},
		{[]string{"Bearer control-token"}, "/control?unexpected=1", `{"op":"status"}`, 403},
		{[]string{"Bearer control-token"}, "/control", strings.Repeat(" ", Limit+1), 400},
		{[]string{"Bearer control-token"}, "/control", `{"op":"status"}`, 200},
	} {
		req := httptest.NewRequest("POST", test.path, strings.NewReader(test.body))
		req.Header["Authorization"] = test.headers
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if recorder.Code != test.status {
			t.Errorf("%q status=%d expected=%d", test.path, recorder.Code, test.status)
		}
	}
	if calls != 1 {
		t.Fatalf("authorized handler invoked %d times", calls)
	}
}
