package handler

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connie/internal/pkg/wirejson"
	mockdal "connie/internal/server/dal/mock"
	mockhttp "connie/internal/server/handler/mock"
	"connie/internal/server/httpx"
	"connie/internal/server/model"
	mockservice "connie/internal/server/service/mock"
)

func TestObserverCookieRoutingPrecedence(t *testing.T) {
	l := newCollabL1(t)
	for _, tc := range []struct {
		method, path, bearer string
		status               int
	}{
		{"GET", "/v1/collab/spaces", "user-a", 200},
		{"GET", "/v1/collab/missing", "user-a", 404},
		{"CUSTOM", "/v1/collab/spaces", "user-a", 405},
		{"GET", "/v1/poll?executor_id=pc-1&agent_id=codex-1", "executor", 200},
		{"POST", "/fixture/feishu", "", 401},
		{"GET", "/v1/missing", "", 404},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			w := httptest.NewRecorder()
			l.app.ServeHTTP(w, req)
			l.expect(w, tc.status)
			req.Header.Set("Cookie", observerCookie+"=test")
			w = httptest.NewRecorder()
			l.app.ServeHTTP(w, req)
			l.expect(w, 403)
		})
	}
}

func TestTransportBoundariesWithoutDatabase(t *testing.T) {
	d := fixtureEnvelope(t, "msg-dispatch-2")
	r := &testServer{t: t, app: &Server{config: Config{mock: true, fixture: "fixture"}}}
	r.app.mockRoutes = r.app.newMockRoutes(nil, nil)
	r.post("/fixture/feishu", "", d, 401)
	r.expect(r.request("POST", "/fixture/feishu", "fixture", "text/plain", wirejson.JSONBytes(d)), 415)
	r.expect(r.request("POST", "/fixture/feishu", "fixture", "application/json", []byte(`{"version":1,"\u0076ersion":1}`)), 400)
	r.expect(r.request("POST", "/fixture/feishu", "fixture", "application/json", bytes.Repeat([]byte(" "), model.MaxEnvelope+1)), 413)
	r.app = &Server{}
	r.post("/fixture/feishu", "fixture", d, 404)
	r.expect(r.request("GET", "/fixture/tasks/task-2", "fixture", "", nil), 404)
	segments, err := httpx.EscapedSegments("/v1/artifacts/%2E/a%2Fb%252Fc")
	if err != nil || segments[2] != "." || segments[3] != "a/b%2Fc" {
		t.Fatalf("path = %q, %v", segments, err)
	}
	for _, bad := range []string{"/v1/artifacts/a/%FF", "/v1/artifacts/a/..", "/v1/artifacts/a/%XX"} {
		if _, err := httpx.EscapedSegments(bad); err != invalid {
			t.Fatalf("accepted %s", bad)
		}
	}
	req := httptest.NewRequest("POST", "/fixture/feishu", bytes.NewReader(wirejson.JSONBytes(d)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	if _, err := mockhttp.RequestEnvelope(req, "dispatch"); err != unsupportedMedia {
		t.Fatalf("encoding error: %v", err)
	}
}

func TestJSONLineSeparatorsKeepWireSize(t *testing.T) {
	want := "line\u2028paragraph\u2029 " + `\u2028`
	raw := wirejson.JSONBytes(want)
	if !bytes.Contains(raw, []byte("line\u2028paragraph\u2029")) {
		t.Fatalf("unexpected escaping: %q", raw)
	}
	got, err := wirejson.Decode(raw)
	if err != nil || got != want {
		t.Fatalf("round trip %q: %v", got, err)
	}
}

type interruptedBody struct{}

func (interruptedBody) Read(buffer []byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestArtifactStagingWithoutDatabase(t *testing.T) {
	s := mockdal.Artifacts{Dir: t.TempDir()}
	data := []byte("verified")
	digest := sha256.Sum256(data)
	a := mockdal.Artifact{Hash: hex.EncodeToString(digest[:]), Size: int64(len(data))}
	for _, tc := range []struct {
		reader io.Reader
		err    error
	}{
		{interruptedBody{}, io.ErrUnexpectedEOF},
		{strings.NewReader("different"), model.InvalidHash},
	} {
		if _, err := s.Stage(tc.reader, a); !errors.Is(err, tc.err) {
			t.Fatalf("staging error=%v, want %v", err, tc.err)
		}
		entries, err := os.ReadDir(s.Dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("failed write left files: %v %v", entries, err)
		}
	}
	key, err := s.Stage(bytes.NewReader(data), a)
	if err != nil {
		t.Fatal(err)
	}
	a.Key = key
	f, err := s.OpenVerified(&a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(f)
	f.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read %q, %v", got, err)
	}
	if err := os.Remove(filepath.Join(s.Dir, key)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenVerified(&a); err != notReady {
		t.Fatalf("missing copy: %v", err)
	}
}

func TestTransportMessageIDsAreConnectionScoped(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest("POST", "/fixture/feishu", nil)
	req.Header.Set("Authorization", "Bearer fixture")
	ctx := s.ConnContext(req.Context(), nil)
	req = req.WithContext(ctx)
	e := fixtureEnvelope(t, "msg-dispatch-2")
	count := 0
	commit := func() error { count++; return nil }
	if err := mockhttp.ReceiveMessage(httptest.NewRecorder(), req, e, commit); err != nil {
		t.Fatal(err)
	}
	if err := mockhttp.ReceiveMessage(httptest.NewRecorder(), req, e, commit); err != nil {
		t.Fatal(err)
	}
	e.Payload["task_id"] = "different"
	if err := mockhttp.ReceiveMessage(httptest.NewRecorder(), req, e, commit); err != conflict {
		t.Fatalf("reuse: %v", err)
	}
	if count != 2 {
		t.Fatalf("wrong number of business checks: %d", count)
	}
	if err := mockhttp.ReceiveMessage(httptest.NewRecorder(), req.WithContext(s.ConnContext(ctx, nil)), e, commit); err != nil {
		t.Fatal(err)
	}
}

func TestTaskSerializationPreservesLexicalNumbers(t *testing.T) {
	d := fixtureEnvelope(t, "msg-dispatch-2")
	v := mockservice.Task{View: mockservice.TaskView{Dispatch: d}, Dedup: map[string]map[string]Envelope{}}
	e, err := model.DecodeEnvelope(wirejson.JSONBytes(accepted(d)))
	if err != nil {
		t.Fatal(err)
	}
	v.Record(d)
	v.Record(e)
	v.Events = append(v.Events, e)
	v.View.LastEventSeq = 1
	var recovered mockservice.Task
	if err := recovered.Unmarshal(wirejson.JSONBytes(v)); err != nil {
		t.Fatal(err)
	}
	if replay, err := recovered.Replay(e); !replay || err != nil {
		t.Fatalf("replay=%v err=%v", replay, err)
	}
	if wirejson.Num(recovered.Events[0].Payload, "event_seq") != 1 {
		t.Fatal("lost event number after persistence")
	}
}

func TestStartupConfig(t *testing.T) {
	const valid = `{"mock":false,"fixture_bearer":"fixture","executors":[{"executor_id":"pc-1","bearer":"executor","agent_ids":["a"]}],"mock_sources":[],"artifact_media_types":["text/plain"]}`
	cfg, err := ParseConfig([]byte(valid))
	if err != nil || cfg.ttl.Seconds() != 600 || !cfg.registered("pc-1", "a") || !cfg.media["text/plain"] {
		t.Fatalf("config defaults or scope: %v", err)
	}
	for _, bad := range []string{
		strings.Replace(valid, `"executor"`, `"fixture"`, 1),
		strings.Replace(valid, `["a"]`, `["a","a"]`, 1),
		strings.Replace(valid, `"executor"`, `"☃"`, 1),
		strings.TrimSuffix(valid, "}") + `,"confirmation_ttl_seconds":1801}`,
		strings.TrimSuffix(valid, "}") + `,"unknown":true}`,
		strings.TrimSuffix(valid, "}") + `,"input_seeds":[{"artifact_id":"s","type":"text/plain","bytes_base64":"YQ"}]}`,
	} {
		if _, err := ParseConfig([]byte(bad)); err == nil {
			t.Errorf("accepted invalid config %q", bad)
		}
	}
}
