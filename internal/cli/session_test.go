package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	homectl "connie/internal/cli/home"
	"connie/internal/local/collabclient"
	"connie/internal/local/identity"
	"connie/internal/local/ipc"
	"connie/internal/pkg/privatefs"
)

func TestAttachReplacesBindingAfterConfirmedDetach(t *testing.T) {
	t.Setenv("CODEX_THREAD_ID", "")
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	identity := identity.Identity{Version: 1, User: "ipc-token", Control: "control-token", Daemon: "daemon"}
	if err := privatefs.WriteJSON(filepath.Join(home, "config", "identity.json"), identity); err != nil {
		t.Fatal(err)
	}
	i := homectl.Instance{Home: home, Port: 8080, Daemon: &homectl.Component{Generation: "0123456789abcdef"}}
	var oldRegistration string
	state := "attached"
	call := func(ctx context.Context, socket, token string, payload, out any) error {
		req := payload.(map[string]string)
		switch req["op"] {
		case "cooperative_status":
			if req["space_id"] != "old" || req["session_id"] != "cs_switch" ||
				req["registration"] != oldRegistration || req["membership_epoch"] != "1" {
				t.Fatalf("status did not use the old membership: %v", req["space_id"])
			}
			raw, err := json.Marshal(map[string]string{"state": state})
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, out)
		case "attach_cooperative":
			if req["display_name"] != "已有会话" {
				t.Fatalf("session name lost: %q", req["display_name"])
			}
			if req["space_id"] == "old" {
				oldRegistration = req["registration"]
			} else if state != "detached" || req["space_id"] != "new" || req["registration"] == oldRegistration {
				t.Fatalf("attachment did not use a new registration after detach: %s", req["space_id"])
			}
			raw, err := json.Marshal(map[string]any{"session_id": "cs_switch", "space_id": req["space_id"],
				"worker_id": "worker-" + req["space_id"], "attach_mode": "cooperative", "membership_epoch": 1})
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, out)
		default:
			t.Fatalf("unexpected IPC operation %q", req["op"])
			return nil
		}
	}
	options := values{"session": "cs_switch", "space": "old", "cwd": home, "name": "已有会话"}
	if _, err := localSession(t.Context(), i, "attach", options, nil, call, nil); err != nil {
		t.Fatal(err)
	}
	options["space"] = "new"
	delete(options, "name")
	if _, err := localSession(t.Context(), i, "attach", options, nil, call, nil); err == nil {
		t.Fatal("switched projects while the prior membership was still attached")
	}
	state = "detached"
	out, err := localSession(t.Context(), i, "attach", options, nil, call, nil)
	if err != nil || out["space_id"] != "new" || out["state"] != "attached" {
		t.Fatalf("attach to new project: %v, %v", out, err)
	}
}

func TestCooperativeRequestRefresh(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		stale     bool
		renewal   error
		rejection bool
	}{
		{"unauthorized", http.StatusUnauthorized, false, nil, false},
		{"forbidden", http.StatusForbidden, false, nil, false},
		{"stale epoch", http.StatusForbidden, true, nil, false},
		{"still forbidden", http.StatusForbidden, true, nil, true},
		{"refresh denied", http.StatusForbidden, true, errors.New("membership mismatch"), false},
		{"server error", http.StatusServiceUnavailable, false, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refreshes []bool
			var tokens []string
			rejected := &collabclient.HTTPError{Status: tc.status, CredentialStale: tc.stale}
			out, err := cooperativeRequest(func(refresh bool) (string, error) {
				refreshes = append(refreshes, refresh)
				if refresh {
					return "current", tc.renewal
				}
				return "old", nil
			}, func(token string) (map[string]any, error) {
				tokens = append(tokens, token)
				if token == "old" || tc.rejection {
					return nil, rejected
				}
				return map[string]any{"state": "detached"}, nil
			})
			wantTokens, wantRefreshes := []string{"old"}, []bool{false, true}
			wantErr := tc.renewal
			switch {
			case tc.status != http.StatusUnauthorized && !tc.stale:
				wantRefreshes, wantErr = []bool{false}, rejected
			case tc.renewal == nil:
				wantTokens = append(wantTokens, "current")
				if tc.rejection {
					wantErr = rejected
				}
			}
			if err != wantErr || err == nil && out["state"] != "detached" ||
				!reflect.DeepEqual(refreshes, wantRefreshes) || !reflect.DeepEqual(tokens, wantTokens) {
				t.Fatalf("result = %v, error = %v, refresh calls = %v, sent with %v", out, err, refreshes, tokens)
			}
		})
	}
}

func TestCooperativeClaimRejectionAllowsNextClaimAndDetach(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "connie-claim-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, subdir := range []string{"config", "run"} {
		if err := os.Mkdir(filepath.Join(home, subdir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	identity := identity.Identity{Version: 1, User: "ipc-token", Control: "control-token", Daemon: "daemon"}
	if err := privatefs.WriteJSON(filepath.Join(home, "config", "identity.json"), identity); err != nil {
		t.Fatal(err)
	}
	i := homectl.Instance{Home: home, Port: 8080,
		Daemon: &homectl.Component{Generation: "0123456789abcdef"}}
	serverCall := func(ctx context.Context, client *collabclient.HTTP, method, path, token string, body any) (map[string]any, error) {
		if token != "scoped-token" || method != http.MethodPost {
			t.Fatalf("unexpected HTTP request: %s %s", method, path)
		}
		switch path {
		case collabclient.Route("spaces", "space", "router", "messages"):
			want := map[string]any{"text": "follow-up", "item_id": "original", "request_id": "stable"}
			if !reflect.DeepEqual(body, want) {
				t.Fatalf("unexpected message body: %v", body)
			}
			return map[string]any{"work_id": "sent"}, nil
		case collabclient.Route("spaces", "space", "tasks", "valid-task", "reports"):
			return map[string]any{"last_seq": json.Number("1")}, nil
		case collabclient.Route("spaces", "space", "workers", "worker", "detach"):
			return map[string]any{"state": "detached"}, nil
		default:
			t.Fatalf("unexpected route: %s", path)
			return nil, nil
		}
	}
	var firstRequest string
	var proxyDenied bool
	var removedCWD bool
	controlCall := func(ctx context.Context, socket, token string, payload, out any) error {
		if socket != i.Socket() || token != identity.User {
			t.Fatal("incorrect control binding")
		}
		var req map[string]any
		request, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(request, &req); err != nil {
			return err
		}
		var reply any
		switch req["op"] {
		case "attach_cooperative":
			reply = map[string]any{"session_id": "cs_test", "space_id": "space", "worker_id": "worker",
				"attach_mode": "cooperative", "membership_epoch": 1}
		case "member_credential", "task_credential":
			reply = map[string]string{"token": "scoped-token", "server_epoch": "epoch"}
		case "claim_cooperative":
			switch req["task_id"] {
			case "removed-cwd":
				if !removedCWD {
					return ipc.Call(t.Context(), socket, token, payload, out)
				}
				return &ipc.ResponseError{Status: http.StatusBadRequest, Code: "invalid_binding", ClaimOutcome: "not_sent"}
			case "missing-task":
				return &ipc.ResponseError{Status: http.StatusNotFound, Code: "not_found", ClaimOutcome: "not_sent"}
			case "rejected-task":
				return &ipc.ResponseError{Status: http.StatusConflict, Code: "conflict", ClaimOutcome: "rejected"}
			case "valid-task":
				id, _ := req["request_id"].(string)
				if firstRequest == "" {
					firstRequest = id
					return &ipc.ResponseError{Status: http.StatusServiceUnavailable, Code: "claim_outcome_unknown", ClaimOutcome: "unknown"}
				}
				if firstRequest != id {
					t.Fatalf("claim request changed: %s instead of %s", id, firstRequest)
				}
				if !proxyDenied {
					proxyDenied = true
					return &ipc.ResponseError{Status: http.StatusForbidden, Code: "server_rejected", ClaimOutcome: "unknown"}
				}
				reply = map[string]string{"task_id": "valid-task", "claim_id": "claim"}
			}
		}
		if reply == nil {
			t.Fatalf("unexpected IPC operation %v", req["op"])
		}
		raw, err := json.Marshal(reply)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	cwd := filepath.Join(home, "work")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	options := values{"session": "cs_test", "space": "space", "cwd": cwd}
	if _, err := localSession(t.Context(), i, "attach", options, nil, controlCall, serverCall); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONNIE_SESSION_ID", "cs_test")
	out, err := localSession(t.Context(), i, "send", values{"text": "follow-up", "reply-to": "original", "request-id": "stable"}, nil, controlCall, serverCall)
	if err != nil || out["work_id"] != "sent" {
		t.Fatalf("cooperative send: %v, %v", out, err)
	}
	path := filepath.Join(home, "sessions", identity.Daemon, options["session"], "binding.json")
	_, err = localSession(t.Context(), i, "claim", options, []string{"removed-cwd"}, controlCall, serverCall)
	var dial *ipc.DialError
	if !errors.As(err, &dial) {
		t.Fatalf("first IPC dial: %v", err)
	}
	var afterDial sessionBinding
	if err := privatefs.ReadJSON(path, &afterDial); err != nil || afterDial.PendingClaim != "" || afterDial.ClaimRequest != "" {
		t.Fatalf("first unsent claim retained pending state: %v", err)
	}
	if err := os.Remove(cwd); err != nil {
		t.Fatal(err)
	}
	removedCWD = true

	for _, tc := range []struct {
		task, code string
		status     int
		pending    string
	}{
		{"removed-cwd", "invalid_binding", http.StatusBadRequest, ""},
		{"missing-task", "not_found", http.StatusNotFound, ""},
		{"rejected-task", "conflict", http.StatusConflict, ""},
		{"valid-task", "claim_outcome_unknown", http.StatusServiceUnavailable, "valid-task"},
		{"valid-task", "server_rejected", http.StatusForbidden, "valid-task"},
	} {
		_, err := localSession(t.Context(), i, "claim", options, []string{tc.task}, controlCall, serverCall)
		var fault *ipc.ResponseError
		if !errors.As(err, &fault) || fault.Status != tc.status || fault.Code != tc.code {
			t.Fatalf("claim %s: %v", tc.task, err)
		}
		var saved sessionBinding
		if err := privatefs.ReadJSON(path, &saved); err != nil || saved.PendingClaim != tc.pending ||
			(saved.ClaimRequest == "") != (tc.pending == "") {
			t.Fatalf("claim markers: pending=%s request=%s err=%v", saved.PendingClaim, saved.ClaimRequest, err)
		}
	}
	if _, err := localSession(t.Context(), i, "claim", options, []string{"valid-task"}, controlCall, serverCall); err != nil {
		t.Fatal(err)
	}
	if _, err := localSession(t.Context(), i, "report", options, []string{"result"}, controlCall, serverCall); err != nil {
		t.Fatal(err)
	}
	if reply, err := localSession(t.Context(), i, "detach", options, nil, controlCall, serverCall); err != nil || reply["state"] != "detached" {
		t.Fatalf("detach: %v, %v", reply, err)
	}
}

func TestCooperativeAttachUsesCodexThreadName(t *testing.T) {
	for _, tc := range []struct {
		name, command, session, thread, explicit, want string
	}{
		{"attach", "attach", "cs_existing", "native", "", "项目审阅"},
		{"start", "collab start", "cs_existing", "native", "", "项目审阅"},
		{"explicit", "attach", "cs_existing", "native", "我的名称", "我的名称"},
		{"unrelated thread", "attach", "cs_existing", "other", "", "cs_existing"},
		{"invalid title", "attach", "cs_existing", "invalid", "", "cs_existing"},
		{"new unnamed session", "collab start", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(home, "config"), 0700); err != nil {
				t.Fatal(err)
			}
			identity := identity.Identity{Version: 1, User: "ipc-token", Control: "control-token", Daemon: "daemon"}
			if err := privatefs.WriteJSON(filepath.Join(home, "config", "identity.json"), identity); err != nil {
				t.Fatal(err)
			}
			index := "{\"id\":\"native\",\"thread_name\":\"旧名称\"}\n" +
				"{\"id\":\"native\",\"thread_name\":\"项目审阅\"}\n" +
				"{\"id\":\"invalid\",\"thread_name\":\"invalid/title\"}\n"
			if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(index), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CODEX_HOME", home)
			t.Setenv("CODEX_THREAD_ID", tc.thread)
			t.Setenv("CONNIE_SESSION_ID", "")
			instance := homectl.Instance{Home: home, Port: 8080, Daemon: &homectl.Component{Generation: "0123456789abcdef"}}
			options := values{"session": tc.session, "cwd": home, "name": tc.explicit}
			if tc.command == "attach" {
				options["space"] = "space"
			} else {
				options["project-name"] = "Test project"
			}
			call := func(ctx context.Context, socket, token string, payload, out any) error {
				req := payload.(map[string]string)
				if _, exists := req["goal"]; exists || req["project_name"] != options["project-name"] {
					t.Fatalf("unexpected project name in session request: %v", req)
				}
				session := req["session_id"]
				want := first(tc.want, session)
				if !cooperativeSessionID.MatchString(session) || (tc.session != "" && session != tc.session) || req["display_name"] != want {
					t.Fatalf("session %q name %q, want %q", session, req["display_name"], want)
				}
				raw, err := json.Marshal(map[string]any{"session_id": session, "space_id": "space",
					"worker_id": "member", "attach_mode": "cooperative", "membership_epoch": 1})
				if err != nil {
					return err
				}
				return json.Unmarshal(raw, out)
			}
			out, err := localSession(t.Context(), instance, tc.command, options, nil, call, nil)
			if err != nil {
				t.Fatal(err)
			}
			guide, _ := out["collaboration_instructions"].(string)
			if !strings.Contains(guide, "cooperative Worker member") || !strings.Contains(guide, "Connie space space.") ||
				!strings.Contains(guide, "connie skill show") || strings.Contains(guide, "--ack") {
				t.Fatalf("unexpected attachment instructions: %q", guide)
			}
		})
	}
}

func TestCollabStartProjectNameFlag(t *testing.T) {
	spec := collaborationCommands["collab start"]
	v, _, err := options([]string{"--project-name", "Project name", "--name", "Member name"}, "", spec.fields, spec.positional)
	if err != nil || v["project-name"] != "Project name" || v["name"] != "Member name" {
		t.Fatalf("project and member name flags: %v, %v", v, err)
	}
	if _, _, err := options([]string{"--goal", "Old project name"}, "", spec.fields, spec.positional); err == nil {
		t.Fatal("collab start accepted the old project name flag")
	}
}

func TestControlledSendUsesDaemonIPC(t *testing.T) {
	homeDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(homeDir, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	id := identity.Identity{Version: 1, User: "ipc-token", Control: "control-token", Daemon: "daemon"}
	if err := privatefs.WriteJSON(filepath.Join(homeDir, "config", "identity.json"), id); err != nil {
		t.Fatal(err)
	}
	instance := homectl.Instance{Home: homeDir, Port: 8080, Daemon: &homectl.Component{Generation: "0123456789abcdef"}}
	call := func(ctx context.Context, socket, token string, payload, out any) error {
		req := payload.(map[string]string)
		if req["op"] == "attach" {
			return json.Unmarshal([]byte(`{"worker_id":"worker","space_id":"space"}`), out)
		}
		want := map[string]string{"op": "controlled_send", "space_id": "space", "worker_id": "worker",
			"session_id": "session", "item_id": "original", "request_id": "stable", "text": "follow-up"}
		if token != id.User || !reflect.DeepEqual(req, want) {
			t.Fatalf("unexpected daemon request: %v", req)
		}
		return json.Unmarshal([]byte(`{"work_id":"sent"}`), out)
	}
	if _, err := localSession(t.Context(), instance, "attach", values{"mode": "controlled", "tool": "codex", "session": "session", "space": "space"}, nil, call, nil); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONNIE_SESSION_ID", "session")
	for _, target := range []string{"", "router"} {
		out, err := localSession(t.Context(), instance, "send", values{"space": "space", "target": target, "text": "follow-up", "reply-to": "original", "request-id": "stable"}, nil, call, nil)
		if err != nil || out["work_id"] != "sent" {
			t.Fatalf("controlled send: %v, %v", out, err)
		}
	}
	for _, v := range []values{{"target": "another-worker"}, {"space": "another-space"}} {
		if _, err := localSession(t.Context(), instance, "send", v, nil, call, nil); !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("controlled send accepted %v: %v", v, err)
		}
	}
}
