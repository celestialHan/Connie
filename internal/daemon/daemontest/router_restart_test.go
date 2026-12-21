package daemontest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/serverapi"
)

func TestIntegrationMockRouterAcrossServerAndDaemonRestart(t *testing.T) {
	synctest.Test(t, checkMockRouterAcrossServerAndDaemonRestart)
}

func checkMockRouterAcrossServerAndDaemonRestart(t *testing.T) {
	recorded := &recordingHost{}
	f := openProject(t, t.TempDir(), recorded.wrap)
	d := f.Daemon
	home := d.Workspace
	daemonToken := d.Token
	userToken := "user-test"
	f.Post(daemonToken, d.Path()+"/capabilities", "declare", object{"capabilities": object{"http_fallback": true, "tools": []string{"codex"}, "bind_existing": true, "input_busy": true, "exclusive_turn": true}})
	space := f.Post(userToken, serverapi.Route("workbench", "spaces"), "create", object{"name": "test goal"})["space_id"].(string)
	attachToken := f.Post(daemonToken, serverapi.Route("tokens"), "worker-attach", object{"role": "worker", "space_id": space, "session_id": "session", "cwd": home, "attach_proof_hash": auth.Digest([]byte("proof"))})["token"].(string)
	f.Post(attachToken, serverapi.Route("spaces", space, "attachments"), "attach", object{"session_id": "session", "cwd": home, "tool": "codex", "attach_proof": "proof",
		"capabilities": object{"bind_existing": true, "input_busy": true, "exclusive_turn": true}})
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, found, err := d.Store.GetExecution(store.Router, space)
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
	req := httptest.NewRequest(http.MethodPost, serverapi.Route("workbench", "spaces", space, "messages"), &form)
	req.Host = "127.0.0.1"
	req.Header.Set("Origin", "http://"+req.Host)
	req.Header.Set("Authorization", "Bearer "+userToken)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	res := httptest.NewRecorder()
	f.API.ServeHTTP(res, req)
	var message struct {
		ID string `json:"message_id"`
	}
	if res.Code != 202 || json.Unmarshal(res.Body.Bytes(), &message) != nil || message.ID == "" {
		t.Fatalf("image POST: %d %s", res.Code, res.Body)
	}
	firstEpoch := scanEpoch(t, d)
	f.restartServer()
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	next, _, err := d.Store.GetExecution(store.Router, space)
	if err != nil || next.State != "running" || next.Claim != first.Claim || next.Session != first.Session || next.Seq != first.Seq || firstEpoch == "" || firstEpoch != scanEpoch(t, d) {
		t.Fatalf("server restart disturbed live Router: first=%+v next=%+v err=%v", first, next, err)
	}
	if recorded.Spec.ReplyMessageID != message.ID || !strings.HasPrefix(recorded.Text, expectedCollaborationHeader(space)) ||
		strings.Contains(recorded.Text, "Describe the attached image.") || !strings.Contains(recorded.Text, "connie inbox.") || !strings.Contains(recorded.Text, "from=user") ||
		!strings.Contains(recorded.Text, "item="+message.ID) || len(recorded.Images) != 1 ||
		recorded.Images[0].MediaType != "image/png" || !bytes.Equal(recorded.Images[0].Bytes, png) {
		t.Fatalf("Router input did not contain the reminder and original image: %+v, %q", recorded.Spec, recorded.Text)
	}
	d.stop()
	synctest.Wait()
	restarted := newTestEngine(t, d.Home, d.Store, d.HTTP, nil)
	if err := restarted.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	last, _, err := restarted.Store.GetExecution(store.Router, space)
	if err != nil || last.State != "unknown" || last.Claim != first.Claim {
		t.Fatalf("daemon restart without evidence: %+v, %v", last, err)
	}
	if _, err := restarted.Host.Inspect(context.Background(), last.Claim); !errors.Is(err, runtime.ErrUnavailable) {
		t.Fatalf("unknown claim was started: %v", err)
	}
}
